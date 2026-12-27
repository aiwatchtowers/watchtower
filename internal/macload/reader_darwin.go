//go:build darwin

package macload

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include <mach/mach.h>
#include <sys/mount.h>
#include <sys/sysctl.h>
#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/storage/IOBlockStorageDriver.h>
#include <IOKit/storage/IOStorageProtocolCharacteristics.h>

// One reading. Each has_ flag says whether the numbers after it were read.
typedef struct {
	int has_cpu;
	uint32_t ticks[CPU_STATE_MAX];
	int has_mem_used;
	uint64_t mem_used;
	int has_mem_total;
	uint64_t mem_total;
	int has_swap;
	uint64_t swap_used;
	int pressure; // 0 when unread
	int has_disk;
	uint64_t disk_free, disk_total;
	int has_io;
	uint64_t io_read, io_written;
} wt_macload_raw;

static void wt_macload_cpu(mach_port_t host, wt_macload_raw *r) {
	host_cpu_load_info_data_t info;
	mach_msg_type_number_t n = HOST_CPU_LOAD_INFO_COUNT;
	if (host_statistics(host, HOST_CPU_LOAD_INFO, (host_info_t)&info, &n) != KERN_SUCCESS) {
		return;
	}
	for (int i = 0; i < CPU_STATE_MAX; i++) {
		r->ticks[i] = info.cpu_ticks[i];
	}
	r->has_cpu = 1;
}

static void wt_macload_memory(mach_port_t host, wt_macload_raw *r) {
	vm_statistics64_data_t vm;
	mach_msg_type_number_t n = HOST_VM_INFO64_COUNT;
	if (host_statistics64(host, HOST_VM_INFO64, (host_info64_t)&vm, &n) == KERN_SUCCESS) {
		// The counts are not taken at one instant: purgeable can pass internal.
		uint64_t pages = vm.internal_page_count > vm.purgeable_count
			? vm.internal_page_count - vm.purgeable_count : 0;
		pages += (uint64_t)vm.wire_count + vm.compressor_page_count;
		r->mem_used = pages * vm_kernel_page_size;
		r->has_mem_used = 1;
	}
	size_t len = sizeof(r->mem_total);
	r->has_mem_total = sysctlbyname("hw.memsize", &r->mem_total, &len, NULL, 0) == 0;

	struct xsw_usage swap;
	len = sizeof(swap);
	if (sysctlbyname("vm.swapusage", &swap, &len, NULL, 0) == 0) {
		r->swap_used = swap.xsu_used;
		r->has_swap = 1;
	}
	int level = 0;
	len = sizeof(level);
	if (sysctlbyname("kern.memorystatus_vm_pressure_level", &level, &len, NULL, 0) == 0) {
		r->pressure = level;
	}
}

static void wt_macload_disk(wt_macload_raw *r) {
	struct statfs fs;
	if (statfs("/System/Volumes/Data", &fs) != 0) {
		return;
	}
	r->disk_free = fs.f_bavail * fs.f_bsize;
	r->disk_total = fs.f_blocks * fs.f_bsize;
	r->has_disk = 1;
}

enum { WT_MACLOAD_UNKNOWN, WT_MACLOAD_PHYSICAL, WT_MACLOAD_VIRTUAL };

// wt_macload_kind says what the driver sits on. The bytes of a disk image
// (virtual) also pass through the drive that holds it, so they are not
// counted. Unknown: the device is gone, as when an image is being detached.
static int wt_macload_kind(io_registry_entry_t driver) {
	io_registry_entry_t device = IO_OBJECT_NULL;
	if (IORegistryEntryGetParentEntry(driver, kIOServicePlane, &device) != KERN_SUCCESS) {
		return WT_MACLOAD_UNKNOWN;
	}
	CFTypeRef protocol = IORegistryEntryCreateCFProperty(device,
		CFSTR(kIOPropertyProtocolCharacteristicsKey), kCFAllocatorDefault, 0);
	IOObjectRelease(device);
	if (protocol == NULL) {
		return WT_MACLOAD_PHYSICAL; // a device need not state its protocol
	}
	int kind = WT_MACLOAD_PHYSICAL;
	if (CFGetTypeID(protocol) == CFDictionaryGetTypeID()) {
		CFTypeRef type = CFDictionaryGetValue((CFDictionaryRef)protocol,
			CFSTR(kIOPropertyPhysicalInterconnectTypeKey));
		if (type != NULL && CFEqual(type, CFSTR(kIOPropertyPhysicalInterconnectTypeVirtual))) {
			kind = WT_MACLOAD_VIRTUAL;
		}
	}
	CFRelease(protocol);
	return kind;
}

static int wt_macload_number(CFDictionaryRef d, CFStringRef key, uint64_t *out) {
	CFTypeRef v = CFDictionaryGetValue(d, key);
	return v != NULL && CFGetTypeID(v) == CFNumberGetTypeID() &&
		CFNumberGetValue((CFNumberRef)v, kCFNumberSInt64Type, out);
}

// wt_macload_add_driver adds one driver's bytes to r; 0 when they cannot be
// read.
static int wt_macload_add_driver(io_registry_entry_t driver, wt_macload_raw *r) {
	CFTypeRef stats = IORegistryEntryCreateCFProperty(driver,
		CFSTR(kIOBlockStorageDriverStatisticsKey), kCFAllocatorDefault, 0);
	if (stats == NULL) {
		return 0;
	}
	uint64_t read = 0, written = 0;
	int ok = CFGetTypeID(stats) == CFDictionaryGetTypeID() &&
		wt_macload_number((CFDictionaryRef)stats, CFSTR(kIOBlockStorageDriverStatisticsBytesReadKey), &read) &&
		wt_macload_number((CFDictionaryRef)stats, CFSTR(kIOBlockStorageDriverStatisticsBytesWrittenKey), &written);
	CFRelease(stats);
	r->io_read += read;
	r->io_written += written;
	return ok;
}

// wt_macload_io sums the physical drives. One unreadable drive makes the sum
// unread: a partial sum would show as a burst once the drive reads again.
static void wt_macload_io(wt_macload_raw *r) {
	io_iterator_t drivers = IO_OBJECT_NULL;
	// IOServiceGetMatchingServices consumes the matching dictionary.
	if (IOServiceGetMatchingServices(kIOMainPortDefault,
			IOServiceMatching(kIOBlockStorageDriverClass), &drivers) != KERN_SUCCESS) {
		return;
	}
	int found = 0, ok = 1;
	io_registry_entry_t driver;
	while ((driver = IOIteratorNext(drivers)) != IO_OBJECT_NULL) {
		int kind = wt_macload_kind(driver);
		if (kind == WT_MACLOAD_UNKNOWN) {
			ok = 0;
		} else if (kind == WT_MACLOAD_PHYSICAL) {
			found = 1;
			ok = wt_macload_add_driver(driver, r) && ok;
		}
		IOObjectRelease(driver);
	}
	// A drive that came or went during the walk ends it early.
	ok = ok && IOIteratorIsValid(drivers);
	IOObjectRelease(drivers);
	r->has_io = found && ok;
}

static wt_macload_raw wt_macload_read(mach_port_t host) {
	wt_macload_raw r = {0};
	wt_macload_cpu(host, &r);
	wt_macload_memory(host, &r);
	wt_macload_disk(&r);
	wt_macload_io(&r);
	return r;
}
*/
import "C"

import (
	"errors"
	"sync"
	"time"
)

// hostPort is the one host port of the process: every mach_host_self call
// adds a reference to it.
var hostPort = sync.OnceValue(func() C.mach_port_t { return C.mach_host_self() })

type darwinReader struct {
	mu    sync.Mutex // guards ticks, and keeps readings in order
	ticks [C.CPU_STATE_MAX]tickTotal
}

// NewReader returns a Reader over this Mac's own counters.
func NewReader() Reader { return &darwinReader{} }

// Read returns errNothingRead when every source failed.
func (r *darwinReader) Read() (Counters, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	c := Counters{At: time.Now()}
	raw := C.wt_macload_read(hostPort())
	if raw.has_cpu != 0 {
		var total uint64
		for i := range r.ticks {
			total += r.ticks[i].advance(uint32(raw.ticks[i]))
		}
		c.CPUTotal = &total
		c.CPUBusy = new(total - r.ticks[C.CPU_STATE_IDLE].total)
	}
	c.MemUsed = ifRead(raw.has_mem_used, raw.mem_used)
	c.MemTotal = ifRead(raw.has_mem_total, raw.mem_total)
	c.SwapUsed = ifRead(raw.has_swap, raw.swap_used)
	switch raw.pressure {
	case 1:
		c.Pressure = PressureNormal
	case 2:
		c.Pressure = PressureWarning
	case 4:
		c.Pressure = PressureCritical
	}
	c.DiskFree = ifRead(raw.has_disk, raw.disk_free)
	c.DiskTotal = ifRead(raw.has_disk, raw.disk_total)
	c.DiskRead = ifRead(raw.has_io, raw.io_read)
	c.DiskWritten = ifRead(raw.has_io, raw.io_written)
	return orNothingRead(c)
}

var errNothingRead = errors.New("none of the machine's load counters could be read")

// orNothingRead adds errNothingRead to a reading that holds no number.
func orNothingRead(c Counters) (Counters, error) {
	if c == (Counters{At: c.At}) {
		return c, errNothingRead
	}
	return c, nil
}

func ifRead(has C.int, v C.uint64_t) *uint64 {
	if has == 0 {
		return nil
	}
	return new(uint64(v))
}

// tickTotal turns one CPU state's 32-bit tick counter, which wraps, into a
// 64-bit total that does not.
type tickTotal struct {
	seen  bool
	last  uint32
	total uint64
}

// advance takes the counter's next value and returns the total. The step is
// read as signed: a wrap goes forward, and a small step back goes back
// instead of adding 2^32.
func (t *tickTotal) advance(raw uint32) uint64 {
	if !t.seen {
		t.seen, t.total = true, uint64(raw)
	} else {
		t.total += uint64(int64(int32(raw - t.last)))
	}
	t.last = raw
	return t.total
}

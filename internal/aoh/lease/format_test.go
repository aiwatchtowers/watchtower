package lease

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A take, a renewal and a release write this build's format and version;
// a host whose format is older does not take a lease a newer build wrote
// (spec §5), in either direction, and takes it once it runs that format.
func TestAOHLeaseFormatNewerRefusesTake(t *testing.T) {
	w := newWorld(t)
	a, _, _ := w.host("host-a")
	a.SetFormat(2, "v2.0.0")
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	rec, _, ok := w.lease(t)
	require.True(t, ok)
	require.Equal(t, 2, rec.Format)
	require.Equal(t, "v2.0.0", rec.Version)

	w.advance(Renew)
	_, err = tick(t, a)
	require.NoError(t, err)
	rec, _, _ = w.lease(t)
	require.Equal(t, 2, rec.Format, "a renewal keeps the stamp")

	require.NoError(t, a.Release(t.Context(), map[string]uint64{"host-a": 3}, ReleaseIdle))
	rec, _, _ = w.lease(t)
	require.Equal(t, "", rec.Holder)
	require.Equal(t, 2, rec.Format, "a release writes the stamp")

	b, _, _ := w.host("host-b")
	b.SetFormat(1, "v1.0.0")
	st, err = tick(t, b)
	require.ErrorIs(t, err, ErrFormatNewer)
	require.Equal(t, Free, st)
	requireNotHeld(t, b)
	rec, _, _ = w.lease(t)
	require.Equal(t, "", rec.Holder, "the refusal writes nothing")

	// Updated to the same format: taken, the final_seq kept.
	b2, _, _ := w.host("host-b")
	b2.SetFormat(2, "v2.0.1")
	st, err = tick(t, b2)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	rec, _, _ = w.lease(t)
	require.Equal(t, uint64(3), rec.FinalSeq["host-a"])
	require.Equal(t, "v2.0.1", rec.Version)
}

// An older record (no format field) and a host without SetFormat are not
// refused: the check is between two builds that both know formats.
func TestAOHLeaseFormatUnsetNotChecked(t *testing.T) {
	w := newWorld(t)
	w.write(t, "host-c", Record{Holder: "host-c", Epoch: 2, LastWriter: "host-c", Format: 9})
	w.advance(TTL)
	b, _, _ := w.host("host-b")
	st, err := tick(t, b)
	require.NoError(t, err)
	require.Equal(t, Held, st)

	w2 := newWorld(t)
	w2.write(t, "host-c", Record{Holder: "host-c", Epoch: 2, LastWriter: "host-c"})
	w2.advance(TTL)
	a, _, _ := w2.host("host-a")
	a.SetFormat(1, "v1")
	st, err = tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
}

// A host rolled back to an older format does not hold on its own lease a
// newer build wrote (re-hold after a restart, or a renewal) and leaves the
// newer stamp; it does not ask a newer holder for the lease either.
func TestAOHLeaseFormatNewerRefusesRenewAndRequest(t *testing.T) {
	w := newWorld(t)
	a, _, _ := w.host("host-a")
	a.SetFormat(2, "v2")
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)

	b, _, _ := w.host("host-b")
	b.SetFormat(1, "v1")
	_, _ = tick(t, b)
	require.ErrorIs(t, b.RequestHandback(t.Context()), ErrFormatNewer)
	rec, _, _ := w.lease(t)
	require.False(t, rec.HandbackRequested, "no request written")

	old, _, _ := w.host("host-a") // host-a restarted on the older build
	old.SetFormat(1, "v1")
	st, err = tick(t, old)
	require.ErrorIs(t, err, ErrFormatNewer)
	require.Equal(t, Free, st)
	requireNotHeld(t, old)
	rec, _, _ = w.lease(t)
	require.Equal(t, 2, rec.Format, "the newer stamp is kept")
}

// A release that failed under a newer build is pending in the state file;
// the host restarted on an older build retries it. The retry releases the
// lease but never stamps the older format over the newer one, so a peer
// of the older format still refuses to take a lease whose journal the
// newer build wrote.
func TestAOHLeaseFormatRolledBackPendingReleaseKeepsStamp(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(t.TempDir(), StateFileName)
	a, _, ha := w.host("host-a")
	a.SetFormat(2, "v2")
	require.NoError(t, a.Persist(path))
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st)
	ha.set(func(h *hooked) { h.failSave = 1 })
	require.Error(t, a.Release(t.Context(), map[string]uint64{"host-a": 4}, ReleaseHandback))

	old, _, _ := w.host("host-a") // restarted on the older build
	old.SetFormat(1, "v1")
	require.NoError(t, old.Persist(path))
	_, _ = tick(t, old)
	requireNotHeld(t, old)
	rec, _, _ := w.lease(t)
	require.Equal(t, 2, rec.Format, "a rolled-back retry never lowers the format")
	require.Equal(t, "v2", rec.Version)

	b, _, _ := w.host("host-b")
	b.SetFormat(1, "v1")
	_, err = tick(t, b)
	require.ErrorIs(t, err, ErrFormatNewer)
	requireNotHeld(t, b)
}

// A hand-back request stamps nothing but its flag: a newer requester
// leaves the older holder's format on the record, so the holder renews
// and releases it as before, and an older peer can still take it.
func TestAOHLeaseFormatRequestHandbackStampsNothing(t *testing.T) {
	w := newWorld(t)
	a, _, _ := w.host("host-a")
	a.SetFormat(1, "v1")
	_, err := tick(t, a)
	require.NoError(t, err)
	requireHeld(t, a, 1)

	b, _, _ := w.host("host-b")
	b.SetFormat(2, "v2")
	_, _ = tick(t, b)
	require.NoError(t, b.RequestHandback(t.Context()))
	rec, stored, _ := w.lease(t)
	require.True(t, rec.HandbackRequested)
	require.Equal(t, 1, rec.Format, "the request keeps the holder's format")
	require.Equal(t, "v1", rec.Version)

	w.advance(Renew)
	st, err := tick(t, a)
	require.NoError(t, err)
	require.Equal(t, Held, st, "the older holder renews its lease")
	rec, renewed, _ := w.lease(t)
	require.Greater(t, renewed.RecordSeq, stored.RecordSeq, "a renewal was saved")
	require.Equal(t, 1, rec.Format, "renewed with its own format")
	require.NoError(t, a.Release(t.Context(), map[string]uint64{"host-a": 2}, ReleaseHandback))
	rec, _, _ = w.lease(t)
	require.Equal(t, 1, rec.Format)
}

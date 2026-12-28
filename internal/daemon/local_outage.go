package daemon

import "context"

// LocalOutageWatch counts how long the local model has been missing
// (localonly.OutageWatch). Reset ends the count; it is never called while Run
// runs.
type LocalOutageWatch interface {
	Run(ctx context.Context)
	Reset()
}

// SetLocalOutage attaches the count. Call it before Run.
func (d *Daemon) SetLocalOutage(w LocalOutageWatch) { d.localOutage = w }

// resetLocalOutage ends the count of an earlier daemon.
func (d *Daemon) resetLocalOutage() {
	if d.localOutage != nil {
		d.localOutage.Reset()
	}
}

// startLocalOutage runs the count beside the sync loop. A sync pause does not
// stop it: a pressed button works during a pause too, and needs the count.
// The returned stop also ends the count, since nobody watches from then on.
func (d *Daemon) startLocalOutage(ctx context.Context) (stop func()) {
	if d.localOutage == nil {
		return func() {}
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.localOutage.Run(runCtx)
	}()
	return func() {
		cancel()
		<-done
		d.localOutage.Reset()
	}
}

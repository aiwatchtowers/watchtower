package daemon

import "context"

// SetLocalOutage attaches the count of how long the local model has been
// missing (localonly.OutageWatch.Run). Call it before Run.
func (d *Daemon) SetLocalOutage(run func(ctx context.Context)) { d.localOutage = run }

// startLocalOutage runs the count beside the sync loop. A sync pause does not
// stop it: a pressed button works during a pause too, and needs the count.
func (d *Daemon) startLocalOutage(ctx context.Context) (stop func()) {
	if d.localOutage == nil {
		return func() {}
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.localOutage(runCtx)
	}()
	return func() {
		cancel()
		<-done
	}
}

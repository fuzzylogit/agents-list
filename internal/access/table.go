package access

import (
	"context"
	"io"
	"sync"
	"time"
)

// TableOptions configures a Table. Zero values take the defaults.
type TableOptions struct {
	Grace       time.Duration // how long access outlives contact with the Source; default 10 minutes
	Poll        time.Duration // time between snapshots; default 2 seconds
	PollTimeout time.Duration // limit on one snapshot; default 2 seconds
	Silence     time.Duration // a Watch this quiet is broken; default 15 seconds
	StallAfter  time.Duration // a pause this long means we were frozen; default 2 seconds
	MaxPerJob   int           // connections per job; default 10
	OnChange    func(Update)  // called with the table locked: must not block or call the table
	OnCut       func(Update)  // called once the sessions under earlier numbers are closed
}

func (o *TableOptions) defaults() {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&o.Grace, 10*time.Minute)
	def(&o.Poll, 2*time.Second)
	def(&o.PollTimeout, 2*time.Second)
	def(&o.Silence, 15*time.Second)
	def(&o.StallAfter, 2*time.Second)
	if o.MaxPerJob <= 0 {
		o.MaxPerJob = 10
	}
}

// Table holds the current access number of every job and the sessions admitted
// under it. When a number changes, every session under the old one is cut.
//
// It also takes a snapshot every Poll, so an update that Watch loses costs
// seconds. Access needs both: once either has been out of contact for Grace,
// every session is dropped.
type Table struct {
	opt  TableOptions
	kick chan struct{}

	mu       sync.Mutex
	jobs     map[string]*jobAccess
	seq      uint64    // counts updates from Watch
	snapped  time.Time // start of the last snapshot that succeeded
	heard    time.Time // last update or heartbeat from Watch
	ready    bool      // a snapshot has succeeded and Grace has not run out
	tick     time.Time
	resync   bool          // we were frozen: pass nothing until a snapshot is tried
	woke     time.Time     // when that was noticed
	resynced chan struct{} // closed when resync clears
}

type jobAccess struct {
	epoch    int64
	active   bool
	seq      uint64
	sessions map[*Session]struct{}
	cutting  int // cuts in progress
}

func NewTable(opt TableOptions) *Table {
	opt.defaults()
	return &Table{opt: opt, kick: make(chan struct{}, 1), jobs: map[string]*jobAccess{}, tick: time.Now()}
}

// Run follows src until ctx ends, then cuts every session.
func (t *Table) Run(ctx context.Context, src Source) {
	defer t.dropAll()
	t.mu.Lock()
	t.heard = time.Now()
	t.mu.Unlock()
	watching := make(chan struct{})
	go t.watch(ctx, src, watching)
	go t.poll(ctx, src, watching)

	tick := time.NewTicker(min(t.opt.StallAfter/8, t.opt.Grace/4))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			t.onTick()
		}
	}
}

func (t *Table) watch(ctx context.Context, src Source, started chan struct{}) {
	var once sync.Once
	for ctx.Err() == nil {
		wctx, cancel := context.WithCancel(ctx)
		ch, err := src.Watch(wctx)
		once.Do(func() { close(started) })
		if err == nil {
			t.follow(ctx, ch)
		}
		cancel()
		// Watch broke. The next snapshot picks up anything missed meanwhile.
		select {
		case <-ctx.Done():
		case <-time.After(t.opt.Poll / 4):
		}
	}
}

// follow returns when ch closes or stays silent for too long. Only something
// received counts as contact. Opening a Watch does not.
func (t *Table) follow(ctx context.Context, ch <-chan Update) {
	quiet := time.NewTimer(t.opt.Silence)
	defer quiet.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-quiet.C:
			return
		case u, ok := <-ch:
			if !ok {
				return
			}
			quiet.Reset(t.opt.Silence)
			t.mu.Lock()
			t.heard = time.Now()
			t.seq++
			t.applyLocked(u, t.seq) // a heartbeat has no job and changes nothing
			t.mu.Unlock()
		}
	}
}

func (t *Table) poll(ctx context.Context, src Source, watching chan struct{}) {
	// Start watching first, so a change between the two is not lost.
	select {
	case <-watching:
	case <-time.After(t.opt.PollTimeout):
	case <-ctx.Done():
		return
	}
	for ctx.Err() == nil {
		t.mu.Lock()
		seq := t.seq
		t.mu.Unlock()
		began := time.Now()
		pctx, cancel := context.WithTimeout(ctx, t.opt.PollTimeout)
		us, err := src.Snapshot(pctx)
		cancel()
		t.onSnapshot(us, err, seq, began)
		select {
		case <-ctx.Done():
		case <-t.kick:
		case <-time.After(t.opt.Poll):
		}
	}
}

func (t *Table) onSnapshot(us []Update, err error, seq uint64, began time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err == nil {
		seen := make(map[string]bool, len(us))
		for _, u := range us {
			seen[u.JobID] = true
			t.applyLocked(u, 0)
		}
		for id, j := range t.jobs {
			// Leave out jobs that Watch reported after this snapshot began.
			if !seen[id] && j.active && j.seq <= seq {
				t.applyLocked(Update{JobID: id, Epoch: j.epoch}, 0)
			}
		}
		t.snapped = began
		t.ready = elapsed(t.heard) <= t.opt.Grace
	}
	t.expireLocked()
	// Clear only for a snapshot that began after we woke up.
	if t.resync && began.After(t.woke) {
		t.resync = false
		close(t.resynced)
	}
}

// applyLocked is the only place where access changes. A lower number is
// ignored, and at the same number inactive wins, so a late or repeated update
// never restores access.
func (t *Table) applyLocked(u Update, seq uint64) {
	if u.JobID == "" {
		return
	}
	j := t.jobs[u.JobID]
	switch {
	case j == nil:
		// Jobs are never forgotten, or an old update could revive one.
		j = &jobAccess{sessions: map[*Session]struct{}{}}
		t.jobs[u.JobID] = j
	case u.Epoch < j.epoch, u.Epoch == j.epoch && (u.Active || !j.active):
		return
	}
	j.epoch, j.active = u.Epoch, u.Active
	if seq > 0 {
		j.seq = seq
	}
	if t.opt.OnChange != nil {
		t.opt.OnChange(u)
	}
	t.cutLocked(j, func() {
		if t.opt.OnCut != nil {
			t.opt.OnCut(u)
		}
	})
}

// cutLocked closes a job's sessions in the background, then calls then.
func (t *Table) cutLocked(j *jobAccess, then func()) {
	cut := j.sessions
	j.sessions = map[*Session]struct{}{}
	j.cutting++
	for s := range cut {
		s.cancel() // at once, so that Gate can't let one more write through
	}
	go func() {
		cutAll(cut)
		t.mu.Lock()
		j.cutting--
		t.mu.Unlock()
		then()
	}()
}

// Confirm ends access up to and including epoch, and returns nil once every
// session under those numbers is closed. The request is itself an order, so it
// works even if the Source has not delivered the change, and a late update
// can't undo it. A request about an older number changes nothing.
func (t *Table) Confirm(ctx context.Context, jobID string, epoch int64) error {
	if !ValidJobID(jobID) {
		return ErrRefused
	}
	t.mu.Lock()
	t.applyLocked(Update{JobID: jobID, Epoch: epoch}, 0)
	j := t.jobs[jobID]
	t.mu.Unlock()
	for {
		t.mu.Lock()
		done := j.cutting == 0
		t.mu.Unlock()
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func cutAll(ss map[*Session]struct{}) {
	var wg sync.WaitGroup
	for s := range ss {
		wg.Go(s.cut)
	}
	wg.Wait()
}

func (t *Table) expireLocked() {
	if t.ready && max(elapsed(t.snapped), elapsed(t.heard)) > t.opt.Grace {
		t.dropLocked()
	}
}

// dropLocked closes every connection but leaves programs running: losing
// contact doesn't mean a job has ended.
func (t *Table) dropLocked() {
	t.ready = false
	for _, j := range t.jobs {
		t.cutLocked(j, func() {})
	}
}

func (t *Table) dropAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.dropLocked()
}

func (t *Table) onTick() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.checkStallLocked()
	t.tick = time.Now()
	t.expireLocked()
}

// checkStallLocked notices that this process was frozen, or the computer slept.
// Bytes that arrived meanwhile must not pass until we know the current numbers.
func (t *Table) checkStallLocked() {
	if elapsed(t.tick) < t.opt.StallAfter {
		return
	}
	t.tick = time.Now()
	if !t.resync {
		t.resync, t.resynced = true, make(chan struct{})
	}
	t.woke = t.tick
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

// Gate returns nil once it is right to pass data on, and an error if ctx, the
// session's context, has ended. It normally returns at once. After a freeze it
// waits until a fresh snapshot has been tried.
func (t *Table) Gate(ctx context.Context) error {
	for {
		t.mu.Lock()
		t.checkStallLocked()
		wait, ch := t.resync, t.resynced
		t.mu.Unlock()
		if err := ctx.Err(); err != nil || !wait {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

// Admit registers a session if epoch is the job's current number. Call it after
// the login has finished: an answer given during the login can be out of date.
func (t *Table) Admit(ctx context.Context, jobID string, epoch int64) (*Session, error) {
	if err := t.Gate(ctx); err != nil {
		return nil, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expireLocked()
	if err := t.checkLocked(jobID, epoch); err != nil {
		return nil, err
	}
	j := t.jobs[jobID]
	if len(j.sessions) >= t.opt.MaxPerJob {
		return nil, ErrLimit
	}
	s := &Session{}
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.leave = func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		delete(t.jobs[jobID].sessions, s)
	}
	j.sessions[s] = struct{}{}
	return s, nil
}

// Check reports whether epoch is the job's current number right now.
func (t *Table) Check(jobID string, epoch int64) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expireLocked()
	return t.checkLocked(jobID, epoch)
}

// Current returns a job's access number, if it has access now. The proxy uses
// it, because a VM carries no certificate.
func (t *Table) Current(jobID string) (epoch int64, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expireLocked()
	if j := t.jobs[jobID]; j != nil {
		epoch = j.epoch
	}
	return epoch, t.checkLocked(jobID, epoch) == nil
}

func (t *Table) checkLocked(jobID string, epoch int64) error {
	if !t.ready {
		return ErrNotReady
	}
	j := t.jobs[jobID]
	if j == nil || !j.active || epoch < 1 || j.epoch != epoch {
		return ErrRefused
	}
	return nil
}

// Session is one admitted connection and everything opened on its behalf.
type Session struct {
	ctx    context.Context
	cancel context.CancelFunc
	leave  func()

	mu     sync.Mutex
	closed bool
	owned  map[io.Closer]struct{}
}

// Context ends when the session is cut or ends.
func (s *Session) Context() context.Context { return s.ctx }

// Own ties c to the session. If the session has already been cut, Own closes c
// at once and returns false, so a connection that finishes late is never used.
// Own raw sockets, not SSH connections: closing a socket can't block on a peer
// that has stopped reading.
func (s *Session) Own(c io.Closer) bool {
	s.mu.Lock()
	if !s.closed {
		if s.owned == nil {
			s.owned = map[io.Closer]struct{}{}
		}
		s.owned[c] = struct{}{}
		s.mu.Unlock()
		return true
	}
	s.mu.Unlock()
	_ = c.Close()
	return false
}

// Disown closes c and forgets it.
func (s *Session) Disown(c io.Closer) {
	s.mu.Lock()
	delete(s.owned, c)
	s.mu.Unlock()
	_ = c.Close()
}

func (s *Session) cut() {
	s.cancel()
	s.mu.Lock()
	owned := s.owned
	s.owned, s.closed = nil, true
	s.mu.Unlock()
	for c := range owned {
		_ = c.Close()
	}
}

// End is called when the connection finishes on its own.
func (s *Session) End() {
	s.cut()
	s.leave()
}

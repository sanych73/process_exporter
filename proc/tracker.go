package proc

import (
	"errors"
	"fmt"
	"log"
	"maps"
	"os/user"
	"strconv"
	"strings"
	"time"

	seq "github.com/ncabatoff/go-seq/seq"
	common "github.com/sanych73/process_exporter"
)

type (
	// Tracker tracks processes and records metrics.
	Tracker struct {
		// namer determines what processes to track and names them
		namer common.MatchNamer
		// tracked holds the processes are being monitored.  Processes
		// may be blacklisted such that they no longer get tracked by
		// setting their value in the tracked map to nil.
		tracked map[ID]*trackedProc
		// procIds maps PIDs to process identities for ancestry and PID reuse checks.
		procIds map[int]pidState
		// PIDs with missing samples or unresolved ancestry in this scan.
		unavailable map[int]bool
		// scan identifies the current pass through the process list.
		scan uint64
		// firstUpdateAt is the time the first update was run. It allows to
		// count first usage of a process started between two Update() calls
		firstUpdateAt time.Time
		// trackChildren makes Tracker track descendants of procs the
		// namer wanted tracked.
		trackChildren bool
		// Workers still contribute context switches, states and wait channels
		// when per-thread updates are disabled.
		trackThreads bool
		// re-evaluate process matches while the recheck window is open
		recheck bool
		// limit rechecks to this much time
		recheckTimeLimit time.Duration
		username         map[int]string
		debug            bool
	}

	pidState struct {
		id   ID
		seen uint64
	}

	// Only unmatched processes waiting for a parent's group need to be retained.
	candidate struct {
		ID
		Static
		source Proc
		// Iterators without a stable process handle must be sampled before Next.
		buffered *processSample
	}

	processSample struct {
		threadSnapshot
		metrics   Metrics
		missingIO bool
		errors    CollectErrors
		valid     bool
	}

	// Delta is an alias of Counts used to signal that its contents are not
	// totals, but rather the result of subtracting two totals.
	Delta Counts

	trackedThread struct {
		name   string
		accum  Counts
		latest Delta
		sample uint64
		hasIO  bool
	}

	// trackedProc accumulates metrics for a process, as well as
	// remembering an optional GroupName tag associated with it.
	trackedProc struct {
		// static
		static  Static
		metrics Metrics
		hasIO   bool
		wchans  map[string]int
		// lastaccum is the increment to the counters seen in the last update.
		lastaccum Delta
		// groupName is the tag for this proc given by the namer.
		groupName string
		// grouped is false while a previously grouped process has no matching group.
		grouped      bool
		rebase       bool // A failed ungrouped sample left a gap in attribution.
		threadSample uint64
		threads      map[ThreadID]trackedThread
	}

	// ThreadUpdate describes what's changed for a thread since the last cycle.
	ThreadUpdate struct {
		// ThreadName is the name of the thread based on field of stat.
		ThreadName string
		// Latest is how much the counts increased since last cycle.
		Latest Delta
	}

	// Update reports on the latest stats for a process.
	Update struct {
		// GroupName is the name given by the namer to the process.
		GroupName string
		// Latest is how much the counts increased since last cycle.
		Latest Delta
		// Memory is the current memory usage.
		Memory
		// Filedesc is the current fd usage/limit.
		Filedesc
		// Start is the time the process started.
		Start time.Time
		// NumThreads is the number of threads.
		NumThreads uint64
		// States counts the observed threads in each run state.
		States
		// Wchans is how many threads are in each non-zero wchan.
		Wchans map[string]int
		// Threads are the thread updates for this process, if the Tracker
		// has trackThreads==true.
		Threads []ThreadUpdate
	}

	// CollectErrors describes non-fatal errors found while collecting proc
	// metrics.
	CollectErrors struct {
		// Read counts failures to read required process metrics, including
		// status during matching, unless the process disappeared.
		Read int
		// Partial is incremented every time we're unable to collect
		// some metrics (e.g. I/O) for a tracked proc, but we're still able
		// to get the basic stuff like cmdline and core stats.
		Partial int
	}
)

func lessUpdateGroupName(x, y Update) bool { return x.GroupName < y.GroupName }

func lessThreadUpdate(x, y ThreadUpdate) bool { return seq.Compare(x, y) < 0 }

func lessCounts(x, y Counts) bool { return seq.Compare(x, y) < 0 }

func (tp *trackedProc) getUpdate(trackThreads bool) Update {
	u := Update{
		GroupName:  tp.groupName,
		Latest:     tp.lastaccum,
		Memory:     tp.metrics.Memory,
		Filedesc:   tp.metrics.Filedesc,
		Start:      tp.static.StartTime,
		NumThreads: tp.metrics.NumThreads,
		States:     tp.metrics.States,
		Wchans:     tp.wchans,
	}
	if trackThreads {
		for _, tt := range tp.threads {
			if tt.sample != tp.threadSample {
				continue
			}
			u.Threads = append(u.Threads, ThreadUpdate{tt.name, tt.latest})
		}
	}
	return u
}

// NewTracker creates a Tracker.
func NewTracker(namer common.MatchNamer, trackChildren bool, recheck bool, recheckTimeLimit time.Duration, debug bool) *Tracker {
	return &Tracker{
		namer:            namer,
		tracked:          make(map[ID]*trackedProc),
		procIds:          make(map[int]pidState),
		trackChildren:    trackChildren,
		trackThreads:     true,
		recheck:          recheck,
		recheckTimeLimit: recheckTimeLimit,
		username:         make(map[int]string),
		debug:            debug,
	}
}

func (t *Tracker) shouldRecheck(startTime time.Time) bool {
	return t.recheck && (t.recheckTimeLimit == 0 || time.Since(startTime) < t.recheckTimeLimit)
}

// Keep the last readable I/O counters across gaps. If the first read failed,
// the first successful read establishes a baseline, not a lifetime increment.
func (tp *trackedProc) updateCounts(current *Counts, previous Counts, missingIO, hadIO bool) (Delta, bool) {
	if missingIO {
		current.ReadBytes, current.WriteBytes = previous.ReadBytes, previous.WriteBytes
		// Don't charge unobserved work outside a group to a later match.
		hadIO = hadIO && tp.grouped
	} else if !hadIO {
		previous.ReadBytes, previous.WriteBytes = current.ReadBytes, current.WriteBytes
	}
	return current.Sub(previous), hadIO || !missingIO
}

func (tp *trackedProc) updateThreadGauges(pid int, threads []Thread) {
	tp.wchans = make(map[string]int)
	leader := tp.metrics.Wchan
	for _, thread := range threads {
		// /proc/<pid> and /proc/<pid>/task/<pid> describe the same leader.
		if thread.Pid == pid {
			if leader == "" {
				leader = thread.Wchan
			}
			continue
		}
		tp.metrics.States.Add(thread.States)
		if thread.Wchan != "" {
			tp.wchans[strings.ToValidUTF8(thread.Wchan, "\uFFFD")]++
		}
	}
	if leader != "" {
		tp.wchans[strings.ToValidUTF8(leader, "\uFFFD")]++
	}
}

func (tp *trackedProc) update(pid int, s processSample) {
	tp.lastaccum, tp.hasIO = tp.updateCounts(&s.metrics.Counts, tp.metrics.Counts, s.missingIO, tp.hasIO)
	tp.metrics = s.metrics
	if tp.grouped {
		tp.updateThreadGauges(pid, s.threads)
	}

	previousThreadSample := tp.threadSample
	tp.threadSample++

	if len(s.threads) == 0 {
		if !s.listed && s.metrics.NumThreads > 1 {
			return // No task directory snapshot; keep the previous baselines.
		}
		if len(s.unreadable) == 0 {
			tp.threads = nil
			return
		}
	}
	if tp.threads == nil && len(s.threads) > 0 {
		tp.threads = make(map[ThreadID]trackedThread)
	}
	for i, thr := range s.threads {
		missingIO := s.missingThreadIO != nil && s.missingThreadIO[i]
		tt := trackedThread{
			name: thr.ThreadName, accum: thr.Counts, sample: tp.threadSample,
			hasIO: !missingIO,
		}
		delta := Delta(thr.Counts)
		if old, ok := tp.threads[thr.ThreadID]; ok {
			delta, tt.hasIO = tp.updateCounts(&tt.accum, old.accum, missingIO, old.hasIO)
			if old.sample == previousThreadSample {
				tt.latest = delta
			}
		}
		// The process status already supplied the thread group leader's counters.
		if thr.ThreadID.Pid != pid {
			tp.lastaccum.CtxSwitchVoluntary += delta.CtxSwitchVoluntary
			tp.lastaccum.CtxSwitchNonvoluntary += delta.CtxSwitchNonvoluntary
		}
		tp.threads[thr.ThreadID] = tt
	}

	// stat and the task directory are sampled at different times. A busy
	// process may never have the same count in both. Prefer the directory
	// listing, retaining only unreadable tasks across a successful listing.
	if s.listed || uint64(len(s.threads)) == s.metrics.NumThreads {
		for id, tt := range tp.threads {
			if tt.sample != tp.threadSample && !s.unreadable[id.Pid] {
				delete(tp.threads, id)
			}
		}
	}
}

func (t *Tracker) sample(p Proc, id ID, countersOnly bool) processSample {
	getMetrics := p.GetMetrics
	reader, ok := p.(*proc)
	if ok {
		// Usually cached. For a deferred /proc read, verify that the PID
		// still denotes the process for which we resolved the parent.
		if current, err := reader.GetProcID(); err != nil {
			if !processGone(err) {
				return processSample{errors: CollectErrors{Read: 1}}
			}
			return processSample{}
		} else if current != id {
			return processSample{}
		}
		if countersOnly {
			getMetrics = reader.counterMetrics
		}
	}
	metrics, softerrors, err := getMetrics()
	if err != nil {
		if t.debug {
			log.Printf("error reading metrics for %+v: %v", id, err)
		}
		var result processSample
		if !processGone(err) {
			result.errors.Read++
		}
		return result
	}

	s := processSample{metrics: metrics, valid: true}
	if ok {
		// Other partial failures (e.g. smaps) do not invalidate I/O.
		s.missingIO = reader.io == nil
		s.threadSnapshot, err = reader.readThreads(countersOnly, t.trackThreads)
		if s.partial {
			softerrors |= 1
		}
	} else {
		s.threads, err = p.GetThreads()
	}
	if err != nil {
		if t.debug {
			log.Printf("can't read thread metrics for %+v: %v", id, err)
		}
		softerrors |= 1
	}
	s.errors.Partial = softerrors
	return s
}

func (t *Tracker) markUnavailable(pid int) {
	if t.unavailable == nil {
		t.unavailable = make(map[int]bool)
	}
	t.unavailable[pid] = true
}

func (t *Tracker) collect(c candidate, group string, grouped bool, errs *CollectErrors) {
	last := t.tracked[c.ID]
	if !grouped {
		if !t.shouldRecheck(c.StartTime) {
			t.tracked[c.ID] = nil
			return
		}
		// Only previously grouped processes need baselines for a possible return.
		if last == nil {
			return
		}
	}
	var s processSample
	if c.buffered != nil {
		s = *c.buffered
	} else {
		s = t.sample(c.source, c.ID, !grouped)
	}
	errs.Read += s.errors.Read
	errs.Partial += s.errors.Partial
	if !s.valid {
		t.markUnavailable(c.Pid)
		if last != nil {
			last.groupName, last.grouped = group, grouped
			last.rebase = last.rebase || !grouped
		}
		return
	}
	first := last == nil
	reset := !first && last.rebase
	if first || reset {
		// A new process started after tracking began contributes its first
		// valid sample in full, provided I/O is readable at discovery.
		last = &trackedProc{hasIO: !s.missingIO}
		t.tracked[c.ID] = last
	}
	last.static, last.groupName, last.grouped = c.Static, group, grouped
	last.update(c.Pid, s)
	if reset || (first && !c.StartTime.After(t.firstUpdateAt)) {
		last.lastaccum = Delta{}
	}
}

// checkAncestry resolves a pending parent's group first so children inherit
// the group selected in this scrape.
func (t *Tracker) checkAncestry(c candidate, unmatched map[ID]candidate, errs *CollectErrors) {
	delete(unmatched, c.ID)
	if last := t.tracked[c.ID]; last != nil {
		last.grouped = false
	}
	parentID := t.procIds[c.ParentPid].id
	if parent, pending := unmatched[parentID]; pending {
		t.checkAncestry(parent, unmatched, errs)
	}
	if t.unavailable[c.ParentPid] {
		// Retry this subtree next scan, even without -recheck. A failed
		// lookup cannot establish that a new child should be ignored.
		t.markUnavailable(c.Pid)
		if t.tracked[c.ID] != nil {
			t.collect(c, "", false, errs)
		}
		return
	}
	if parent := t.tracked[parentID]; parent != nil && parent.grouped {
		if t.debug {
			log.Printf("matched as %q because child of %+v: %+v", parent.groupName, parentID, c.ID)
		}
		t.collect(c, parent.groupName, true, errs)
		return
	}
	if t.debug {
		log.Printf("ignoring unmatched proc with no matched parent: %+v", c.ID)
	}
	t.collect(c, "", false, errs)
}

func (t *Tracker) lookupUid(uid int) string {
	if name, ok := t.username[uid]; ok {
		return name
	}

	var name string
	uidstr := strconv.Itoa(uid)
	u, err := user.LookupId(uidstr)
	if err != nil {
		name = uidstr
	} else {
		name = u.Username
	}
	t.username[uid] = name
	return name
}

// discover collects direct matches immediately. Only unmatched children have to
// wait until the entire process list (including their ancestors) is known.
func (t *Tracker) discover(iter Iter, unmatched map[ID]candidate, errs *CollectErrors) {
	p := Proc(iter)
	stable, canDefer := iter.(currentProcIter)
	if canDefer {
		p = stable.CurrentProc()
	}
	id, err := p.GetProcID()
	if err != nil {
		if !processGone(err) {
			errs.Read++
			t.markUnavailable(p.GetPid())
			// The PID is listed, but we cannot verify its start time yet.
			// Reuse the baseline only after an exact ID match on a later scan.
			if old, ok := t.procIds[p.GetPid()]; ok {
				old.seen = t.scan
				t.procIds[p.GetPid()] = old
				if last := t.tracked[old.id]; last != nil && !last.grouped {
					last.rebase = true
				}
			}
		}
		if t.debug {
			log.Printf("error getting proc ID for pid %d: %v", p.GetPid(), err)
		}
		return
	}
	if old, ok := t.procIds[id.Pid]; ok && old.id != id {
		delete(t.tracked, old.id)
		delete(unmatched, old.id)
	}
	delete(t.unavailable, id.Pid)
	t.procIds[id.Pid] = pidState{id: id, seen: t.scan}
	last, known := t.tracked[id]
	if known && last == nil {
		return
	}
	c := candidate{ID: id, source: p}
	if last != nil && !t.shouldRecheck(last.static.StartTime) {
		c.Static = last.static
		t.collect(c, last.groupName, last.grouped, errs)
		return
	}
	c.Static, err = p.GetStatic()
	if err != nil {
		if t.debug {
			log.Printf("error reading static details for %+v: %v", id, err)
		}
		if last != nil {
			// Collection retries status and accounts for any failure itself.
			c.Static = last.static
			t.collect(c, last.groupName, last.grouped, errs)
		} else {
			t.markUnavailable(id.Pid)
			if errors.Is(err, errReadStatus) {
				errs.Read++
			}
		}
		return
	}
	if last != nil && c.Cgroups == nil {
		c.Cgroups = last.static.Cgroups
	}
	wanted, group := t.namer.MatchAndName(common.ProcAttributes{
		Name:      c.Name,
		Cmdline:   c.Cmdline,
		Cgroups:   c.Cgroups,
		Username:  t.lookupUid(c.EffectiveUID),
		PID:       c.Pid,
		StartTime: c.StartTime,
	})
	if wanted {
		group = strings.ToValidUTF8(group, "\uFFFD")
		if t.debug {
			log.Printf("matched as %q: %+v", group, id)
		}
		t.collect(c, group, true, errs)
		return
	}
	if !t.trackChildren {
		t.collect(c, "", false, errs)
		return
	}
	if !canDefer {
		// Older Iter implementations expose only the current item, which is
		// invalidated by Next. Buffer this candidate before advancing.
		sample := t.sample(p, id, false)
		c.buffered = &sample
	} else if reader, ok := p.(*proc); ok {
		// Recheck PID and start time if this process eventually needs a sample.
		reader.procid, reader.stat = nil, nil
	}
	unmatched[id] = c
}

// Update modifies the tracker's internal state based on what it reads from
// iter.  Tracks any new procs the namer wants tracked, and updates
// its metrics for existing tracked procs.  Returns nonfatal errors
// and the status of all tracked procs, or an error if fatal.
func (t *Tracker) Update(iter Iter) (CollectErrors, []Update, error) {
	// AllProcs enumerates the whole directory up front. Its iterator's
	// Close can only report that initial error, so no rollback is needed.
	if pi, ok := iter.(*procIterator); ok {
		if pi.err != nil {
			return CollectErrors{}, nil, fmt.Errorf("Error reading procs: %v", pi.Close())
		}
		return t.scanProcs(iter)
	}
	// A caller-supplied iterator can fail after yielding some processes.
	// Commit neither new identities nor counter increments until Close.
	next := *t
	next.procIds = maps.Clone(t.procIds)
	next.tracked = maps.Clone(t.tracked)
	for id, p := range next.tracked {
		if p != nil {
			cloned := *p
			cloned.threads = maps.Clone(p.threads)
			next.tracked[id] = &cloned
		}
	}
	errs, updates, err := next.scanProcs(iter)
	if err == nil {
		*t = next
	}
	return errs, updates, err
}

func (t *Tracker) scanProcs(iter Iter) (CollectErrors, []Update, error) {
	if t.firstUpdateAt.IsZero() {
		t.firstUpdateAt = time.Now()
	}

	t.scan++
	t.unavailable = nil
	var colErrs CollectErrors
	unmatched := make(map[ID]candidate)
	for iter.Next() {
		t.discover(iter, unmatched, &colErrs)
	}
	if err := iter.Close(); err != nil {
		return colErrs, nil, fmt.Errorf("Error reading procs: %v", err)
	}
	for pid, state := range t.procIds {
		if state.seen != t.scan {
			delete(t.tracked, state.id)
			delete(t.procIds, pid)
		}
	}
	for _, c := range unmatched {
		t.checkAncestry(c, unmatched, &colErrs)
	}

	tp := []Update{}
	for id, tproc := range t.tracked {
		if tproc != nil && tproc.grouped && !t.unavailable[id.Pid] {
			tp = append(tp, tproc.getUpdate(t.trackThreads))
			tproc.wchans = nil // Only the returned update needs this scrape's counts.
		}
	}
	return colErrs, tp, nil
}

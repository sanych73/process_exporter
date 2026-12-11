package proc

import (
	"fmt"
	"log"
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
		// scan identifies the current pass through the process list.
		scan uint64
		// firstUpdateAt is the time the first update was run. It allows to
		// count first usage of a process started between two Update() calls
		firstUpdateAt time.Time
		// trackChildren makes Tracker track descendants of procs the
		// namer wanted tracked.
		trackChildren bool
		// re-evaluate process matches while the recheck window is open
		recheck bool
		// limit rechecks to this much time
		recheckTimeLimit time.Duration
		username         map[int]string
		debug            bool
	}

	pidState struct {
		id              ID
		lastIgnoredScan uint64
	}

	// Delta is an alias of Counts used to signal that its contents are not
	// totals, but rather the result of subtracting two totals.
	Delta Counts

	trackedThread struct {
		name   string
		accum  Counts
		latest Delta
		sample uint64
		wchan  string
	}

	// trackedProc accumulates metrics for a process, as well as
	// remembering an optional GroupName tag associated with it.
	trackedProc struct {
		// lastUpdate is used internally during the update cycle to find which procs have exited
		lastUpdate time.Time
		// static
		static  Static
		metrics Metrics
		// lastaccum is the increment to the counters seen in the last update.
		lastaccum Delta
		// groupName is the tag for this proc given by the namer.
		groupName string
		// grouped is false while a previously grouped process has no matching group.
		grouped      bool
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
		// Read is incremented every time GetMetrics() returns an error.
		// This means we failed to load even the basics for the process,
		// and not just because it disappeared on us.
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

func (tp *trackedProc) getUpdate() Update {
	u := Update{
		GroupName:  tp.groupName,
		Latest:     tp.lastaccum,
		Memory:     tp.metrics.Memory,
		Filedesc:   tp.metrics.Filedesc,
		Start:      tp.static.StartTime,
		NumThreads: tp.metrics.NumThreads,
		States:     tp.metrics.States,
		Wchans:     make(map[string]int),
	}
	if tp.metrics.Wchan != "" {
		u.Wchans[tp.metrics.Wchan] = 1
	}
	if len(tp.threads) > 1 {
		for _, tt := range tp.threads {
			if tt.sample != tp.threadSample {
				continue
			}
			u.Threads = append(u.Threads, ThreadUpdate{tt.name, tt.latest})
			if tt.wchan != "" {
				u.Wchans[tt.wchan]++
			}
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
		recheck:          recheck,
		recheckTimeLimit: recheckTimeLimit,
		username:         make(map[int]string),
		debug:            debug,
	}
}

func (t *Tracker) track(groupName string, idinfo IDInfo) {
	if tracked := t.tracked[idinfo.ID]; tracked != nil {
		tracked.groupName = groupName
		tracked.grouped = true
		return
	}

	tproc := trackedProc{groupName: groupName, grouped: true, static: idinfo.Static}
	tproc.update(idinfo.Pid, idinfo.Metrics, time.Time{}, idinfo.Threads)

	// Processes already running when tracking began establish a baseline.
	if !idinfo.StartTime.After(t.firstUpdateAt) {
		tproc.lastaccum = Delta{}
	}

	t.tracked[idinfo.ID] = &tproc
}

func (t *Tracker) shouldRecheck(startTime time.Time) bool {
	return t.recheck && (t.recheckTimeLimit == 0 || time.Since(startTime) < t.recheckTimeLimit)
}

func (t *Tracker) ignore(id ID, startTime time.Time) {
	if !t.shouldRecheck(startTime) {
		t.tracked[id] = nil
	}
}

func (tp *trackedProc) update(pid int, metrics Metrics, now time.Time, threads []Thread) {
	tp.lastaccum = metrics.Counts.Sub(tp.metrics.Counts)
	tp.metrics = metrics
	tp.lastUpdate = now

	previousThreadSample := tp.threadSample
	tp.threadSample++

	if len(threads) < 2 {
		if metrics.NumThreads <= 1 {
			tp.threads = nil
		}
		return
	}
	if tp.threads == nil {
		tp.threads = make(map[ThreadID]trackedThread)
	}
	for _, thr := range threads {
		tt := trackedThread{thr.ThreadName, thr.Counts, Delta{}, tp.threadSample, thr.Wchan}
		delta := Delta(thr.Counts)
		if old, ok := tp.threads[thr.ThreadID]; ok {
			delta = thr.Counts.Sub(old.accum)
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

	// Keep baselines for threads that an incomplete snapshot may have skipped.
	if uint64(len(threads)) == metrics.NumThreads {
		for id, tt := range tp.threads {
			if tt.sample != tp.threadSample {
				delete(tp.threads, id)
			}
		}
	}
}

// handleProc updates the tracker if it's a known and not ignored proc.
// It returns a candidate for matching when the process is new or was rechecked.
// It is not an error if the process disappears while we are reading
// its info out of /proc, it just means nothing will be returned and
// the tracker will be unchanged.
func (t *Tracker) handleProc(proc Proc, updateTime time.Time) (*IDInfo, CollectErrors) {
	var cerrs CollectErrors
	procID, err := proc.GetProcID()
	if err != nil {
		if t.debug {
			log.Printf("error getting proc ID for pid %+v: %v", proc.GetPid(), err)
		}
		return nil, cerrs
	}

	// Mark ignored processes as seen without collecting their metrics.
	last, known := t.tracked[procID]
	recheck := last != nil && t.shouldRecheck(last.static.StartTime)
	if known && (last == nil || (!last.grouped && !recheck)) {
		t.tracked[procID] = nil
		t.procIds[procID.Pid] = pidState{id: procID, lastIgnoredScan: t.scan}
		return nil, cerrs
	}

	metrics, softerrors, err := proc.GetMetrics()
	if err != nil {
		if t.debug {
			log.Printf("error reading metrics for %+v: %v", procID, err)
		}
		// This usually happens due to the proc having exited, i.e.
		// we lost the race.  We don't count that as an error.
		if err != ErrProcNotExist {
			cerrs.Read++
		}
		return nil, cerrs
	}

	var threads []Thread
	threads, err = proc.GetThreads()
	if err != nil {
		if t.debug {
			log.Printf("can't read thread metrics for %+v: %v", procID, err)
		}
		softerrors |= 1
	}
	cerrs.Partial += softerrors

	for _, thread := range threads {
		// The process stat already supplied the thread group leader's state.
		if thread.ThreadID.Pid != procID.Pid {
			metrics.States.Add(thread.States)
		}
	}

	if known {
		last.update(procID.Pid, metrics, updateTime, threads)
		if !recheck {
			return nil, cerrs
		}
	}

	static, err := proc.GetStatic()
	if err != nil {
		if t.debug {
			log.Printf("error reading static details for %+v: %v", procID, err)
		}
		return nil, cerrs
	}

	idinfo := &IDInfo{procID, static, metrics, threads}
	if known {
		if idinfo.Cgroups == nil {
			idinfo.Cgroups = last.static.Cgroups
		}
		last.static = idinfo.Static
		return idinfo, cerrs
	}

	if t.debug {
		log.Printf("found new proc: %s", idinfo)
	}
	// Remove an earlier identity for this PID before recording the new one.
	if old, ok := t.procIds[procID.Pid]; ok {
		delete(t.tracked, old.id)
	}
	t.procIds[procID.Pid] = pidState{id: procID}
	return idinfo, cerrs
}

// update scans procs, removes exited processes, and returns candidates for matching.
func (t *Tracker) update(procs Iter) ([]IDInfo, CollectErrors, error) {
	var candidates []IDInfo
	var colErrs CollectErrors
	var now = time.Now()
	t.scan++

	for procs.Next() {
		candidate, cerrs := t.handleProc(procs, now)
		if candidate != nil {
			candidates = append(candidates, *candidate)
		}
		colErrs.Read += cerrs.Read
		colErrs.Partial += cerrs.Partial
	}

	err := procs.Close()
	if err != nil {
		return nil, colErrs, fmt.Errorf("Error reading procs: %v", err)
	}

	// Ignored processes record their presence without a metrics update.
	for procID, pinfo := range t.tracked {
		if pinfo == nil {
			if t.procIds[procID.Pid].lastIgnoredScan == t.scan {
				continue
			}
		} else if pinfo.lastUpdate == now {
			continue
		}
		delete(t.tracked, procID)
		delete(t.procIds, procID.Pid)
	}

	return candidates, colErrs, nil
}

// checkAncestry resolves a pending parent's group first so children inherit
// the group selected in this scrape.
func (t *Tracker) checkAncestry(idinfo IDInfo, unmatched map[ID]IDInfo) {
	delete(unmatched, idinfo.ID)
	parentID := t.procIds[idinfo.ParentPid].id
	if parent, pending := unmatched[parentID]; pending {
		t.checkAncestry(parent, unmatched)
	}
	if parent := t.tracked[parentID]; parent != nil && parent.grouped {
		if t.debug {
			log.Printf("matched as %q because child of %+v: %+v", parent.groupName, parentID, idinfo)
		}
		t.track(parent.groupName, idinfo)
		return
	}
	if t.debug {
		log.Printf("ignoring unmatched proc with no matched parent: %+v", idinfo)
	}
	t.ignore(idinfo.ID, idinfo.StartTime)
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

// Update modifies the tracker's internal state based on what it reads from
// iter.  Tracks any new procs the namer wants tracked, and updates
// its metrics for existing tracked procs.  Returns nonfatal errors
// and the status of all tracked procs, or an error if fatal.
func (t *Tracker) Update(iter Iter) (CollectErrors, []Update, error) {
	if t.firstUpdateAt.IsZero() {
		t.firstUpdateAt = time.Now()
	}

	candidates, colErrs, err := t.update(iter)
	if err != nil {
		return colErrs, nil, err
	}

	// Resolve direct matches before looking for a matching ancestor.
	unmatched := make(map[ID]IDInfo)
	for _, idinfo := range candidates {
		nacl := common.ProcAttributes{
			Name:      idinfo.Name,
			Cmdline:   idinfo.Cmdline,
			Cgroups:   idinfo.Cgroups,
			Username:  t.lookupUid(idinfo.EffectiveUID),
			PID:       idinfo.Pid,
			StartTime: idinfo.StartTime,
		}
		wanted, gname := t.namer.MatchAndName(nacl)
		if wanted {
			gname = strings.ToValidUTF8(gname, "\uFFFD")
			if t.debug {
				log.Printf("matched as %q: %+v", gname, idinfo)
			}
			t.track(gname, idinfo)
			continue
		}
		if tracked := t.tracked[idinfo.ID]; tracked != nil {
			// Keep the counters while the process has no eligible group.
			tracked.grouped = false
		}
		unmatched[idinfo.ID] = idinfo
	}

	for _, idinfo := range unmatched {
		if t.trackChildren {
			t.checkAncestry(idinfo, unmatched)
		} else {
			t.ignore(idinfo.ID, idinfo.StartTime)
		}
	}

	tp := []Update{}
	for _, tproc := range t.tracked {
		if tproc != nil && tproc.grouped {
			tp = append(tp, tproc.getUpdate())
		}
	}
	return colErrs, tp, nil
}

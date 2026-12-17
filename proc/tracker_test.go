package proc

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/sanych73/process_exporter/config"
)

// Verify that the tracker finds and tracks or ignores procs based on the
// namer, and that it can distinguish between two procs with the same pid
// but different start time.
func TestTrackerBasic(t *testing.T) {
	p1, p2, p3 := 1, 2, 3
	n1, n2, n3, n4 := "g1", "g2", "g3", "g4"
	t1, t2, t3 := time.Unix(1, 0).UTC(), time.Unix(2, 0).UTC(), time.Unix(3, 0).UTC()

	tests := []struct {
		procs []IDInfo
		want  []Update
	}{
		{
			[]IDInfo{newProcStart(p1, n1, 1), newProcStart(p3, n3, 1)},
			[]Update{{GroupName: n1, Start: t1, Wchans: msi{}}},
		},
		{
			// p3 (ignored) has exited and p2 has appeared
			[]IDInfo{newProcStart(p1, n1, 1), newProcStart(p2, n2, 2)},
			[]Update{{GroupName: n1, Start: t1, Wchans: msi{}}, {GroupName: n2, Start: t2, Wchans: msi{}}},
		},
		{
			// p1 has exited and a new proc with a new name has taken its pid
			[]IDInfo{newProcStart(p1, n4, 3), newProcStart(p2, n2, 2)},
			[]Update{{GroupName: n4, Start: t3, Wchans: msi{}}, {GroupName: n2, Start: t2, Wchans: msi{}}},
		},
	}
	// Note that n3 should not be tracked according to our namer.
	tr := NewTracker(newNamer(n1, n2, n4), false, false, 0, false)

	opts := cmpopts.SortSlices(lessUpdateGroupName)
	for i, tc := range tests {
		_, got, err := tr.Update(procInfoIter(tc.procs...))
		noerr(t, err)
		if diff := cmp.Diff(got, tc.want, opts); diff != "" {
			t.Errorf("%d: update differs: (-got +want)\n%s", i, diff)
		}
	}
}

// TestTrackerChildren verifies that when the tracker is asked to track
// children, processes not selected by the namer are still tracked if
// they're children of ones that are.
func TestTrackerChildren(t *testing.T) {
	p1, p2, p3 := 1, 2, 3
	n1, n2, n3 := "g1", "g2", "g3"
	// In this test everything starts at time t1 for simplicity
	t1 := time.Unix(0, 0).UTC()

	tests := []struct {
		procs []IDInfo
		want  []Update
	}{
		{
			[]IDInfo{
				newProcParent(p1, n1, 0),
				newProcParent(p2, n2, p1),
			},
			[]Update{{GroupName: n2, Start: t1, Wchans: msi{}}},
		},
		{
			[]IDInfo{
				newProcParent(p1, n1, 0),
				newProcParent(p2, n2, p1),
				newProcParent(p3, n3, p2),
			},
			[]Update{{GroupName: n2, Start: t1, Wchans: msi{}}, {GroupName: n2, Start: t1, Wchans: msi{}}},
		},
	}
	// Only n2 and children of n2s should be tracked
	tr := NewTracker(newNamer(n2), true, false, 0, false)

	for i, tc := range tests {
		_, got, err := tr.Update(procInfoIter(tc.procs...))
		noerr(t, err)
		if diff := cmp.Diff(got, tc.want); diff != "" {
			t.Errorf("%d: update differs: (-got +want)\n%s", i, diff)
		}
	}
}

// TestTrackerMetrics verifies that the updates returned by the tracker
// match the input we're giving it.
func TestTrackerMetrics(t *testing.T) {
	p, n, tm := 1, "g1", time.Unix(0, 0).UTC()

	tests := []struct {
		proc IDInfo
		want Update
	}{
		{
			piinfost(p, n, Counts{1, 2, 3, 4, 5, 6, 0, 0}, Memory{ResidentBytes: 7, VirtualBytes: 8},
				Filedesc{1, 10}, 9, States{Sleeping: 1}),
			Update{n, Delta{}, Memory{ResidentBytes: 7, VirtualBytes: 8}, Filedesc{1, 10}, tm,
				9, States{Sleeping: 1}, msi{}, nil},
		},
		{
			piinfost(p, n, Counts{2, 3, 4, 5, 6, 7, 0, 0}, Memory{ResidentBytes: 1, VirtualBytes: 2},
				Filedesc{2, 20}, 1, States{Running: 1}),
			Update{n, Delta{1, 1, 1, 1, 1, 1, 0, 0}, Memory{ResidentBytes: 1, VirtualBytes: 2},
				Filedesc{2, 20}, tm, 1, States{Running: 1}, msi{}, nil},
		},
	}
	tr := NewTracker(newNamer(n), false, false, 0, false)

	for i, tc := range tests {
		_, got, err := tr.Update(procInfoIter(tc.proc))
		noerr(t, err)
		if diff := cmp.Diff(got, []Update{tc.want}); diff != "" {
			t.Errorf("%d: update differs: (-got +want)\n%s", i, diff)
		}
	}
}

func TestTrackerThreadStates(t *testing.T) {
	seed := t.TempDir()
	writeProcFixture(t, seed, "1077936128")
	dir := t.TempDir()
	noerr(t, os.CopyFS(dir, os.DirFS(seed)))
	pdir := filepath.Join(dir, "14804")
	task := filepath.Join(pdir, "task")
	threadFiles := os.DirFS(filepath.Join(seed, "14804"))
	stat, err := os.ReadFile(filepath.Join(pdir, "stat"))
	noerr(t, err)
	writeStat := func(path, tid, state, numThreads string) {
		t.Helper()
		fields := strings.Fields(string(stat))
		fields[0], fields[2], fields[19] = tid, state, numThreads
		noerr(t, os.WriteFile(filepath.Join(path, "stat"), []byte(strings.Join(fields, " ")+"\n"), 0o644))
	}

	fs, err := NewFS(dir, false)
	noerr(t, err)
	tr := NewTracker(newNamer("process-exporte"), false, false, 0, false)
	check := func(want States) {
		t.Helper()
		_, updates, err := tr.Update(fs.AllProcs())
		noerr(t, err)
		if len(updates) != 1 || updates[0].States != want {
			t.Fatalf("updates = %+v, want states %+v", updates, want)
		}
	}

	leader := filepath.Join(task, "14804")
	noerr(t, os.CopyFS(leader, threadFiles))
	writeStat(pdir, "14804", "S", "1")
	check(States{Sleeping: 1})

	worker := filepath.Join(task, "14805")
	noerr(t, os.CopyFS(worker, threadFiles))
	writeStat(pdir, "14804", "S", "2")
	writeStat(worker, "14805", "D", "2")
	writeStat(leader, "14804", "R", "2") // State changed between the two stat reads.
	check(States{Sleeping: 1, Waiting: 1})

	noerr(t, os.Remove(filepath.Join(leader, "stat")))
	check(States{Sleeping: 1, Waiting: 1})
	noerr(t, os.Remove(filepath.Join(worker, "stat")))
	check(States{Sleeping: 1})
}

func TestTrackerThreads(t *testing.T) {
	p, n, tm := 1, "g1", time.Unix(0, 0).UTC()

	tests := []struct {
		proc IDInfo
		want Update
	}{
		{
			piinfo(p, n, Counts{}, Memory{}, Filedesc{1, 1}, 1),
			Update{n, Delta{}, Memory{}, Filedesc{1, 1}, tm, 1, States{}, msi{}, nil},
		}, {
			piinfot(p, n, Counts{}, Memory{}, Filedesc{1, 1}, []Thread{
				{ThreadID(ID{p, 0}), "t1", Counts{1, 2, 3, 4, 5, 6, 0, 0}, "", States{}},
				{ThreadID(ID{p + 1, 0}), "t2", Counts{1, 1, 1, 1, 1, 1, 0, 0}, "", States{}},
			}),
			Update{n, Delta{}, Memory{}, Filedesc{1, 1}, tm, 2, States{}, msi{},
				[]ThreadUpdate{
					{"t1", Delta{}},
					{"t2", Delta{}},
				},
			},
		}, {
			piinfot(p, n, Counts{}, Memory{}, Filedesc{1, 1}, []Thread{
				{ThreadID(ID{p, 0}), "t1", Counts{2, 3, 4, 5, 6, 7, 0, 0}, "", States{}},
				{ThreadID(ID{p + 1, 0}), "t2", Counts{2, 2, 2, 2, 2, 2, 0, 0}, "", States{}},
				{ThreadID(ID{p + 2, 0}), "t2", Counts{1, 1, 1, 1, 1, 1, 0, 0}, "", States{}},
			}),
			Update{n, Delta{}, Memory{}, Filedesc{1, 1}, tm, 3, States{}, msi{},
				[]ThreadUpdate{
					{"t1", Delta{1, 1, 1, 1, 1, 1, 0, 0}},
					{"t2", Delta{1, 1, 1, 1, 1, 1, 0, 0}},
					{"t2", Delta{}},
				},
			},
		}, {
			piinfot(p, n, Counts{}, Memory{}, Filedesc{1, 1}, []Thread{
				{ThreadID(ID{p, 0}), "t1", Counts{2, 3, 4, 5, 6, 7, 0, 0}, "", States{}},
				{ThreadID(ID{p + 2, 0}), "t2", Counts{1, 2, 3, 4, 5, 6, 0, 0}, "", States{}},
			}),
			Update{n, Delta{}, Memory{}, Filedesc{1, 1}, tm, 2, States{}, msi{},
				[]ThreadUpdate{
					{"t1", Delta{}},
					{"t2", Delta{0, 1, 2, 3, 4, 5, 0, 0}},
				},
			},
		},
	}
	tr := NewTracker(newNamer(n), false, false, 0, false)

	opts := cmpopts.SortSlices(lessThreadUpdate)
	for i, tc := range tests {
		_, got, err := tr.Update(procInfoIter(tc.proc))
		noerr(t, err)
		if diff := cmp.Diff(got, []Update{tc.want}, opts); diff != "" {
			t.Errorf("%d: update differs: (-got +want)\n%s, %v, %v", i, diff, got[0].Threads, tc.want.Threads)
		}
	}
}

func TestTrackerContextSwitches(t *testing.T) {
	const (
		pid       = 1
		groupName = "g1"
	)
	counts := func(voluntary, nonvoluntary uint64) Counts {
		return Counts{CtxSwitchVoluntary: voluntary, CtxSwitchNonvoluntary: nonvoluntary}
	}
	worker := func(tid int, start uint64, switches Counts) Thread {
		return Thread{ThreadID: ThreadID(ID{tid, start}), ThreadName: "worker", Counts: switches}
	}

	scrapes := []struct {
		name       string
		start      uint64
		numThreads int
		leader     Counts
		workers    []Thread
		want       Counts
	}{
		{
			name: "baseline", numThreads: 3, leader: counts(100, 20),
			workers: []Thread{worker(2, 0, counts(10, 4)), worker(3, 0, counts(30, 8))},
		},
		{
			name: "worker exits", numThreads: 2, leader: counts(103, 21),
			workers: []Thread{worker(3, 0, counts(32, 11))}, want: counts(5, 4),
		},
		{
			name: "leader alone", numThreads: 1, leader: counts(107, 23), want: counts(4, 2),
		},
		{
			name: "new worker", numThreads: 2, leader: counts(110, 25),
			workers: []Thread{worker(2, 1, counts(6, 1))}, want: counts(9, 3),
		},
		{
			name: "incomplete thread snapshot", numThreads: 3, leader: counts(112, 26),
			workers: []Thread{worker(3, 1, counts(9, 3))}, want: counts(11, 4),
		},
		{
			name: "missing thread snapshot", numThreads: 3, leader: counts(114, 27), want: counts(2, 1),
		},
		{
			name: "threads recovered", numThreads: 3, leader: counts(115, 28),
			workers: []Thread{worker(2, 1, counts(8, 3)), worker(3, 1, counts(12, 5))}, want: counts(6, 5),
		},
		{
			name: "counter reset", numThreads: 3, leader: counts(1, 29),
			workers: []Thread{worker(2, 1, counts(1, 4)), worker(3, 1, counts(13, 6))}, want: counts(1, 3),
		},
		{
			name: "PID reused by a new process", start: 2, numThreads: 2, leader: counts(40, 5),
			workers: []Thread{worker(2, 2, counts(9, 3))}, want: counts(49, 8),
		},
	}

	tr := NewTracker(newNamer(groupName), false, false, 0, false)
	tr.firstUpdateAt = time.Unix(0, 0)
	for _, scrape := range scrapes {
		t.Run(scrape.name, func(t *testing.T) {
			info := piinfo(pid, groupName, scrape.leader, Memory{}, Filedesc{1, 1}, scrape.numThreads)
			info.ID, info.Static = newProcIDStatic(pid, 0, scrape.start, groupName, nil)
			if len(scrape.workers) > 0 {
				// The task status can be sampled later than the process status.
				leader := Thread{ThreadID: ThreadID(info.ID), ThreadName: "leader", Counts: counts(500, 300)}
				info.Threads = append([]Thread{leader}, scrape.workers...)
			}

			_, got, err := tr.Update(procInfoIter(info))
			noerr(t, err)
			if len(got) != 1 {
				t.Fatalf("got %d updates, want 1", len(got))
			}
			if diff := cmp.Diff(Delta(scrape.want), got[0].Latest); diff != "" {
				t.Errorf("context switch delta differs (-want +got):\n%s", diff)
			}
			if got, want := len(got[0].Threads), len(info.Threads); got != want {
				t.Errorf("got %d thread updates, want %d", got, want)
			}
		})
	}
}

type countingProcIter struct {
	Iter
	metricReads int
	threadReads int
	staticReads int
	staticErr   error
}

type countingProc struct {
	Proc
	reads *countingProcIter
}

func (it *countingProcIter) CurrentProc() Proc {
	return countingProc{it.Iter.(currentProcIter).CurrentProc(), it}
}

func (p countingProc) GetStatic() (Static, error) {
	p.reads.staticReads++
	if p.reads.staticErr != nil {
		return Static{}, p.reads.staticErr
	}
	return p.Proc.GetStatic()
}

func (p countingProc) GetMetrics() (Metrics, int, error) {
	p.reads.metricReads++
	return p.Proc.GetMetrics()
}

func (p countingProc) GetThreads() ([]Thread, error) {
	p.reads.threadReads++
	return p.Proc.GetThreads()
}

func TestTrackerCollectsOnlyGroupedProcesses(t *testing.T) {
	// Children are deliberately listed first. Only the matched family should
	// be sampled, even though -recheck keeps reconsidering the other family.
	procs := []IDInfo{
		newProcParent(4, "worker", 3), newProcStart(3, "ignored", 1),
		newProcParent(2, "worker", 1), newProcStart(1, "matched", 1),
	}
	for i := range procs {
		procs[i].Memory.USSBytes = uint64(procs[i].Pid)
	}
	tr := NewTracker(newNamer("matched"), true, true, 0, false)
	for range 2 {
		iter := &countingProcIter{Iter: procInfoIter(procs...)}
		errs, updates, err := tr.Update(iter)
		noerr(t, err)
		if iter.metricReads != 2 || iter.threadReads != 2 || errs != (CollectErrors{}) {
			t.Fatalf("read metrics %d times and threads %d times, errors %+v", iter.metricReads, iter.threadReads, errs)
		}
		var uss uint64
		for _, update := range updates {
			uss += update.USSBytes
		}
		if len(updates) != 2 || uss != 3 {
			t.Fatalf("updates = %+v, want only PIDs 1 and 2", updates)
		}
	}
}

func TestTrackerRegistersNewProcessOnlyAfterSuccessfulScan(t *testing.T) {
	tr := NewTracker(newNamer("matched"), false, false, 0, false)
	tr.firstUpdateAt = time.Unix(0, 0)
	info := newProcStart(1, "matched", 1)
	info.ReadBytes = 100
	iter := procInfoIter(info)
	iter.err = errors.New("incomplete scan")
	if _, _, err := tr.Update(iter); err == nil {
		t.Fatal("expected scan error")
	}

	info.ReadBytes = 130
	_, updates, err := tr.Update(procInfoIter(info))
	noerr(t, err)
	if len(updates) != 1 || updates[0].Latest.ReadBytes != 130 {
		t.Fatalf("updates = %+v, want all 130 bytes on the first successful scan", updates)
	}
}

func TestTrackerChildrenWithCursorOnlyIterator(t *testing.T) {
	// A library caller may implement Iter without supplying stable Proc handles.
	type cursorOnly struct{ Iter }
	parent := newProcStart(1, "matched", 1)
	child := newProcParent(2, "worker", 1)
	child.Memory.USSBytes = 10
	tr := NewTracker(newNamer("matched"), true, false, 0, false)
	_, updates, err := tr.Update(cursorOnly{procInfoIter(child, parent)})
	noerr(t, err)
	var uss uint64
	for _, update := range updates {
		uss += update.USSBytes
	}
	if len(updates) != 2 || uss != 10 {
		t.Fatalf("updates = %+v, want the parent and its 10-byte child", updates)
	}
}

type beforeResolveIter struct {
	*procIterator
	beforeResolve func()
}

func (it beforeResolveIter) Close() error {
	it.beforeResolve()
	return it.procIterator.Close()
}

func newFamilyFixture(t *testing.T) (*FS, string, string) {
	t.Helper()
	dir := t.TempDir()
	writeProcFixture(t, dir, "1077936128")
	// The fixture process is a child of PID 10884.
	pdir := filepath.Join(dir, "14804")
	parent := filepath.Join(dir, "10884")
	noerr(t, os.CopyFS(parent, os.DirFS(pdir)))
	stat, err := os.ReadFile(filepath.Join(pdir, "stat"))
	noerr(t, err)
	fields := strings.Fields(string(stat))
	fields[0], fields[1], fields[3] = "10884", "(parent)", "1"
	noerr(t, os.WriteFile(filepath.Join(parent, "stat"), []byte(strings.Join(fields, " ")), 0o644))

	fs, err := NewFS(dir, false)
	noerr(t, err)
	return fs, parent, pdir
}

func TestTrackerDeferredReadRejectsReusedPID(t *testing.T) {
	fs, _, pdir := newFamilyFixture(t)
	stat, err := os.ReadFile(filepath.Join(pdir, "stat"))
	noerr(t, err)
	tr := NewTracker(newNamer("parent"), true, false, 0, false)
	iter := beforeResolveIter{fs.AllProcs().(*procIterator), func() {
		replacement := strings.Fields(string(stat))
		replacement[21] = "987654" // same PID, different start time
		noerr(t, os.WriteFile(filepath.Join(pdir, "stat"), []byte(strings.Join(replacement, " ")), 0o644))
	}}
	_, updates, err := tr.Update(iter)
	noerr(t, err)
	if len(updates) != 1 || updates[0].GroupName != "parent" {
		t.Fatalf("updates = %+v, want only the parent before the replacement is matched", updates)
	}
	_, updates, err = tr.Update(fs.AllProcs())
	noerr(t, err)
	if len(updates) != 2 {
		t.Fatalf("updates = %+v, want the replacement to inherit on the next scan", updates)
	}
}

func TestTrackerStatusReadErrors(t *testing.T) {
	dir := t.TempDir()
	writeProcFixture(t, dir, "1077936128")
	pdir := filepath.Join(dir, "14804")
	noerr(t, os.Mkdir(filepath.Join(pdir, "task"), 0o755))
	fs, err := NewFS(dir, false)
	noerr(t, err)
	tr := NewTracker(newNamer("process-exporte"), true, true, 0, false)
	check := func(want CollectErrors, count int) {
		t.Helper()
		got, updates, err := tr.Update(fs.AllProcs())
		noerr(t, err)
		if got != want || len(updates) != count {
			t.Fatalf("got errors %+v and %d updates, want %+v and %d updates", got, len(updates), want, count)
		}
	}
	status := filepath.Join(pdir, "status")
	// First discovery, then recheck of the successfully tracked process.
	for range 2 {
		noerr(t, os.Rename(status, status+".saved"))
		// A directory fails to read as a file even when running as root.
		noerr(t, os.Mkdir(status, 0o755))
		check(CollectErrors{Read: 1}, 0)
		noerr(t, os.Remove(status))
		check(CollectErrors{}, 0) // missing status after exit
		noerr(t, os.Rename(status+".saved", status))
		check(CollectErrors{}, 1)
	}
}

func TestTrackerRecheckReadsOnlyCounterBaselinesWhileUngrouped(t *testing.T) {
	dir := t.TempDir()
	writeProcFixture(t, dir, "1077936128")
	pdir := filepath.Join(dir, "14804")
	noerr(t, os.Mkdir(filepath.Join(pdir, "task"), 0o755))
	fs, err := NewFS(dir, false)
	noerr(t, err)
	fs.GatherSMaps = true
	cfg, err := (config.MatcherRules{{Name: "matched", ExeRules: []string{"worker"}}}).ToConfig()
	noerr(t, err)
	tr := NewTracker(cfg.MatchNamers, true, true, 0, false)
	scrape := func(name, readBytes string) (CollectErrors, []Update) {
		t.Helper()
		noerr(t, os.WriteFile(filepath.Join(pdir, "cmdline"), []byte(name+"\x00"), 0o644))
		io := "rchar: 0\nwchar: 0\nsyscr: 0\nsyscw: 0\nread_bytes: " + readBytes + "\nwrite_bytes: 0\ncancelled_write_bytes: 0\n"
		noerr(t, os.WriteFile(filepath.Join(pdir, "io"), []byte(io), 0o644))
		errs, updates, err := tr.Update(fs.AllProcs())
		noerr(t, err)
		return errs, updates
	}
	// A missing smaps_rollup is a partial error only when collection was requested.
	if errs, updates := scrape("worker", "10"); errs.Partial != 1 || len(updates) != 1 {
		t.Fatalf("initial scrape: errors %+v, updates %+v", errs, updates)
	}
	limits := filepath.Join(pdir, "limits")
	noerr(t, os.Rename(limits, limits+".saved"))
	if errs, updates := scrape("ignored", "100"); errs != (CollectErrors{}) || len(updates) != 0 {
		t.Fatalf("ungrouped scrape: errors %+v, updates %+v", errs, updates)
	}
	noerr(t, os.Rename(limits+".saved", limits))
	if errs, updates := scrape("worker", "105"); errs.Partial != 1 || len(updates) != 1 || updates[0].Latest.ReadBytes != 5 {
		t.Fatalf("regrouped scrape: errors %+v, updates %+v, want a 5-byte delta", errs, updates)
	}
}

func TestTrackerIgnoresUnmatchedWithoutChildren(t *testing.T) {
	tr := NewTracker(newNamer("matched"), false, false, 0, false)
	scrape := func(wantReads, wantUpdates int, infos ...IDInfo) {
		t.Helper()
		iter := &countingProcIter{Iter: procInfoIter(infos...)}
		_, updates, err := tr.Update(iter)
		noerr(t, err)
		if iter.metricReads != wantReads || iter.threadReads != wantReads {
			t.Errorf("read metrics %d times and threads %d times, want %d each", iter.metricReads, iter.threadReads, wantReads)
		}
		if len(updates) != wantUpdates {
			t.Errorf("got %d updates, want %d", len(updates), wantUpdates)
		}
	}

	parent := newProcStart(1, "matched", 1)
	exited := newProcParent(2, "unmatched child", parent.Pid)
	reused := newProcStart(3, "unmatched", 1)
	scrape(1, 1, parent, exited, reused)
	scrape(1, 1, parent, exited, reused)

	replacement := newProcStart(reused.Pid, "matched", 2)
	scrape(2, 2, parent, replacement)
	for _, id := range []ID{exited.ID, reused.ID} {
		if _, ok := tr.tracked[id]; ok {
			t.Errorf("cached ignore entry still exists for %+v", id)
		}
	}
	if _, ok := tr.procIds[exited.Pid]; ok {
		t.Errorf("PID index still contains exited process %d", exited.Pid)
	}
	if got := tr.procIds[reused.Pid].id; got != replacement.ID {
		t.Errorf("PID index has %+v, want %+v", got, replacement.ID)
	}
}

func TestTrackerRechecksUnmatchedWithoutChildren(t *testing.T) {
	for _, tc := range []struct {
		name      string
		limit     time.Duration
		start     time.Time
		wantReads int
	}{
		{name: "unlimited", start: time.Unix(1, 0), wantReads: 1},
		{name: "inside time limit", limit: time.Hour, start: time.Now(), wantReads: 1},
		{name: "after time limit", limit: time.Hour, start: time.Unix(1, 0), wantReads: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewTracker(newNamer("matched"), false, true, tc.limit, false)
			info := newProcStart(1, "unmatched", 1)
			info.Static.StartTime = tc.start
			_, _, err := tr.Update(procInfoIter(info))
			noerr(t, err)

			info.Static.Name = "matched"
			iter := &countingProcIter{Iter: procInfoIter(info)}
			_, updates, err := tr.Update(iter)
			noerr(t, err)
			if iter.metricReads != tc.wantReads || len(updates) != tc.wantReads {
				t.Errorf("got %d metric reads and %d updates, want %d each", iter.metricReads, len(updates), tc.wantReads)
			}
		})
	}
}

func TestTrackerChangeName(t *testing.T) {
	oldStart := time.Unix(1, 0)
	newStart := time.Now().Add(-time.Minute)
	for _, tc := range []struct {
		name      string
		recheck   bool
		limit     time.Duration
		start     time.Time
		staticErr error
		wantGroup string
		wantReads int
	}{
		{name: "disabled", start: oldStart, wantGroup: "before"},
		{name: "unlimited", recheck: true, start: oldStart, wantGroup: "after", wantReads: 1},
		{name: "inside time limit", recheck: true, limit: time.Hour, start: newStart, wantGroup: "after", wantReads: 1},
		{name: "after time limit", recheck: true, limit: time.Hour, start: oldStart, wantGroup: "before"},
		{name: "unreadable attributes", recheck: true, start: oldStart, staticErr: errors.New("unreadable"), wantGroup: "before", wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewTracker(newNamer("before", "after"), false, tc.recheck, tc.limit, false)
			info := newProcStart(1, "before", 1)
			info.Static.StartTime = tc.start
			info.Metrics.Counts.ReadBytes = 100
			_, updates, err := tr.Update(procInfoIter(info))
			noerr(t, err)
			if len(updates) != 1 || updates[0].GroupName != "before" {
				t.Fatalf("initial updates = %+v, want the before group", updates)
			}

			info.Static.Name = "after"
			info.Metrics.Counts.ReadBytes = 110
			iter := &countingProcIter{Iter: procInfoIter(info), staticErr: tc.staticErr}
			_, updates, err = tr.Update(iter)
			noerr(t, err)
			if iter.staticReads != tc.wantReads {
				t.Errorf("read process attributes %d times, want %d", iter.staticReads, tc.wantReads)
			}
			if len(updates) != 1 || updates[0].GroupName != tc.wantGroup {
				t.Fatalf("updates = %+v, want the %s group", updates, tc.wantGroup)
			}
			if got := updates[0].Latest.ReadBytes; got != 10 {
				t.Errorf("read byte delta = %d, want 10", got)
			}
		})
	}
}

func TestTrackerRechecksCmdline(t *testing.T) {
	dir := t.TempDir()
	writeProcFixture(t, dir, "1077936128")
	fs, err := NewFS(dir, false)
	noerr(t, err)

	rules := config.MatcherRules{
		{Name: "before", CmdlineRules: []string{"--before$"}},
		{Name: "after", CmdlineRules: []string{"--after$"}},
	}
	cfg, err := rules.ToConfig()
	noerr(t, err)
	tr := NewTracker(cfg.MatchNamers, false, true, 0, false)
	cmdline := filepath.Join(dir, "14804", "cmdline")
	for _, name := range []string{"before", "after"} {
		noerr(t, os.WriteFile(cmdline, []byte("worker\x00--"+name+"\x00"), 0o644))
		_, updates, err := tr.Update(fs.AllProcs())
		noerr(t, err)
		if len(updates) != 1 || updates[0].GroupName != name {
			t.Fatalf("updates = %+v, want the %s group", updates, name)
		}
	}
}

func TestTrackerRechecksCgroups(t *testing.T) {
	dir := t.TempDir()
	writeProcFixture(t, dir, "1077936128")
	fs, err := NewFS(dir, false)
	noerr(t, err)
	rules := config.MatcherRules{{Name: "{{.ExeBase}}:{{.Cgroups}}", CmdlineRules: []string{".+"}}}
	cfg, err := rules.ToConfig()
	noerr(t, err)
	tr := NewTracker(cfg.MatchNamers, false, true, 0, false)
	pdir := filepath.Join(dir, "14804")
	cgroup := filepath.Join(pdir, "cgroup")
	checkGroup := func(want string) {
		t.Helper()
		_, updates, err := tr.Update(fs.AllProcs())
		noerr(t, err)
		if len(updates) != 1 || updates[0].GroupName != want {
			t.Fatalf("updates = %+v, want the %q group", updates, want)
		}
	}

	noerr(t, os.WriteFile(filepath.Join(pdir, "cmdline"), []byte("worker\x00"), 0o644))
	noerr(t, os.Remove(cgroup))
	checkGroup("worker:[]")
	noerr(t, os.WriteFile(cgroup, []byte("0::/before\n"), 0o644))
	checkGroup("worker:[/before]")
	noerr(t, os.Remove(cgroup))
	noerr(t, os.WriteFile(filepath.Join(pdir, "cmdline"), []byte("renamed\x00"), 0o644))
	checkGroup("renamed:[/before]")
	noerr(t, os.WriteFile(cgroup, []byte("0::/after\n"), 0o644))
	checkGroup("renamed:[/after]")
	noerr(t, os.WriteFile(cgroup, nil, 0o644))
	checkGroup("renamed:[]")
}

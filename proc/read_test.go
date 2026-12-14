package proc

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

type (
	// procIDInfos implements procs using a slice of already
	// populated ProcIdInfo.  Used for testing.
	procIDInfos []IDInfo
)

func (p procIDInfos) get(i int) Proc {
	return &p[i]
}

func (p procIDInfos) length() int {
	return len(p)
}

func procInfoIter(ps ...IDInfo) *procIterator {
	return &procIterator{procs: procIDInfos(ps), idx: -1}
}

func allprocs(procpath string) Iter {
	fs, err := NewFS(procpath, false)
	if err != nil {
		cwd, _ := os.Getwd()
		panic("can't read " + procpath + ", cwd=" + cwd + ", err=" + fmt.Sprintf("%v", err))
	}
	return fs.AllProcs()
}

func TestReadFixture(t *testing.T) {
	procs := allprocs("../fixtures")
	var pii IDInfo

	count := 0
	for procs.Next() {
		count++
		var err error
		pii, err = procinfo(procs)
		noerr(t, err)
	}
	err := procs.Close()
	noerr(t, err)
	if count != 1 {
		t.Fatalf("got %d procs, want 1", count)
	}

	wantprocid := ID{Pid: 14804, StartTimeRel: 0x4f27b}
	if diff := cmp.Diff(pii.ID, wantprocid); diff != "" {
		t.Errorf("procid differs: (-got +want)\n%s", diff)
	}

	stime, _ := time.Parse(time.RFC3339Nano, "2017-10-19T22:52:51.19Z")
	wantstatic := Static{
		Name:         "process-exporte",
		Cmdline:      []string{"./process-exporter", "-procnames", "bash"},
		Cgroups:      []string{"/system.slice/docker-8dde0b0d6e919baef8d635cd9399b22639ed1e400eaec1b1cb94ff3b216cf3c3.scope"},
		ParentPid:    10884,
		StartTime:    stime,
		EffectiveUID: 1000,
	}
	if diff := cmp.Diff(pii.Static, wantstatic); diff != "" {
		t.Errorf("static differs: (-got +want)\n%s", diff)
	}

	wantmetrics := Metrics{
		Counts: Counts{
			CPUUserTime:           0.1,
			CPUSystemTime:         0.04,
			ReadBytes:             1814455,
			WriteBytes:            0,
			MajorPageFaults:       0x2ff,
			MinorPageFaults:       0x643,
			CtxSwitchVoluntary:    72,
			CtxSwitchNonvoluntary: 6,
		},
		Memory: Memory{
			ResidentBytes: 0x7b1000,
			VirtualBytes:  0x1061000,
			VmSwapBytes:   0x2800,
		},
		Filedesc: Filedesc{
			Open:  5,
			Limit: 0x400,
		},
		NumThreads: 7,
		States:     States{Sleeping: 1},
	}
	if diff := cmp.Diff(pii.Metrics, wantmetrics); diff != "" {
		t.Errorf("metrics differs: (-got +want)\n%s", diff)
	}
}

func TestProcessCachePerScan(t *testing.T) {
	dir := t.TempDir()
	writeProcFixture(t, dir, "1077936128")
	fs, err := NewFS(dir, false)
	noerr(t, err)
	nextScan := func() Iter {
		procs := fs.AllProcs()
		if !procs.Next() {
			t.Fatal("no process in fixture")
		}
		return procs
	}

	first := nextScan()
	counts, partial, err := first.GetCounts()
	noerr(t, err)
	wchan, err := first.GetWchan()
	noerr(t, err)
	if partial != 0 || counts.ReadBytes == 0 || wchan != "" {
		t.Fatal("expected readable I/O and an empty wait channel")
	}

	pdir := filepath.Join(dir, "14804")
	const io = "rchar: 0\nwchar: 0\nsyscr: 0\nsyscw: 0\nread_bytes: 0\nwrite_bytes: 0\ncancelled_write_bytes: 0\n"
	noerr(t, os.WriteFile(filepath.Join(pdir, "io"), []byte(io), 0o644))
	noerr(t, os.WriteFile(filepath.Join(pdir, "wchan"), []byte("futex_wait"), 0o644))
	metrics, partial, err := first.GetMetrics()
	noerr(t, err)
	noerr(t, first.Close())
	if partial != 0 || metrics.Counts != counts || metrics.Wchan != wchan {
		t.Errorf("same scan did not reuse values: %+v, partial=%d", metrics, partial)
	}

	second := nextScan()
	metrics, partial, err = second.GetMetrics()
	noerr(t, err)
	if partial != 0 || metrics.ReadBytes != 0 || metrics.Wchan != "futex_wait" {
		t.Errorf("new scan did not refresh values: %+v, partial=%d", metrics, partial)
	}
	noerr(t, os.Remove(filepath.Join(pdir, "io")))
	noerr(t, os.Remove(filepath.Join(pdir, "wchan")))
	counts, partial, err = second.GetCounts()
	noerr(t, err)
	wchan, err = second.GetWchan()
	noerr(t, err)
	noerr(t, second.Close())
	if partial != 0 || counts != metrics.Counts || wchan != metrics.Wchan {
		t.Errorf("GetMetrics did not populate cache: %+v, wchan=%q, partial=%d", counts, wchan, partial)
	}
}

func TestTruncatedIO(t *testing.T) {
	dir := t.TempDir()
	writeProcFixture(t, dir, "1077936128")
	const truncated = "rchar: 0\nwchar: 0\nsyscr: 0\nsyscw: 0\nread_bytes: 123\n"
	noerr(t, os.WriteFile(filepath.Join(dir, "14804", "io"), []byte(truncated), 0o644))

	procs := allprocs(dir)
	if !procs.Next() {
		t.Fatal("no process in fixture")
	}
	metrics, partial, err := procs.GetMetrics()
	noerr(t, err)
	noerr(t, procs.Close())
	if partial != 1 || metrics.ReadBytes != 0 || metrics.WriteBytes != 0 {
		t.Errorf("truncated io: partial=%d read=%d write=%d", partial, metrics.ReadBytes, metrics.WriteBytes)
	}
}

func TestReadUSS(t *testing.T) {
	dir := t.TempDir()
	writeProcFixture(t, dir, "1077936128")
	const smaps = `00400000-00600000 ---p 00000000 00:00 0 [rollup]
Private_Clean: 3 kB
Private_Dirty: 5 kB
`
	noerr(t, os.WriteFile(filepath.Join(dir, "14804", "smaps_rollup"), []byte(smaps), 0o644))

	fs, err := NewFS(dir, false)
	noerr(t, err)
	fs.GatherSMaps = true
	procs := fs.AllProcs()
	if !procs.Next() {
		t.Fatal("no procs in fixture")
	}
	metrics, _, err := procs.GetMetrics()
	noerr(t, err)
	noerr(t, procs.Close())
	if got, want := metrics.Memory.USSBytes, uint64(8*1024); got != want {
		t.Errorf("USSBytes = %d, want %d", got, want)
	}
}

func TestReadThreadsFromTaskFiles(t *testing.T) {
	dir := t.TempDir()
	writeProcFixture(t, dir, "1077936128")
	procs := allprocs(dir)
	if !procs.Next() {
		t.Fatal("no process in fixture")
	}
	if _, err := procs.GetThreads(); err == nil {
		t.Fatal("missing task directory should report a read error")
	}

	pdir := filepath.Join(dir, "14804")
	for _, tid := range []int{14804, 14805} {
		tdir := filepath.Join(pdir, "task", strconv.Itoa(tid))
		noerr(t, os.MkdirAll(tdir, 0o755))
		// A thread needs no cmdline or cgroup to supply its metrics.
		for _, file := range []string{"stat", "status", "io", "wchan"} {
			data, err := os.ReadFile(filepath.Join(pdir, file))
			noerr(t, err)
			if file == "stat" {
				data = []byte(strings.Replace(string(data), "(process-exporte)", "(worker)", 1))
			}
			noerr(t, os.WriteFile(filepath.Join(tdir, file), data, 0o644))
		}
		if tid == 14804 {
			threads, err := procs.GetThreads()
			noerr(t, err)
			if threads != nil {
				t.Fatalf("single task returned %+v", threads)
			}
		}
	}
	threads, err := procs.GetThreads()
	noerr(t, err)
	if len(threads) != 2 {
		t.Fatalf("got %d threads, want 2", len(threads))
	}
	seen := map[int]bool{}
	for _, thread := range threads {
		seen[thread.Pid] = true
		if thread.StartTimeRel != 0x4f27b || thread.ThreadName != "worker" ||
			thread.Sleeping != 1 || thread.CtxSwitchVoluntary != 72 || thread.ReadBytes != 1814455 {
			t.Errorf("unexpected task metrics: %+v", thread)
		}
	}
	if !seen[14804] || !seen[14805] {
		t.Errorf("unexpected task IDs: %v", seen)
	}
	noerr(t, os.Rename(filepath.Join(pdir, "task", "14804"), filepath.Join(dir, "leader")))
	threads, err = procs.GetThreads()
	noerr(t, err)
	if len(threads) != 1 || threads[0].Pid != 14805 || threads[0].Sleeping != 1 {
		t.Errorf("missing state for lone worker: %+v", threads)
	}
	noerr(t, procs.Close())
}

func noerr(t *testing.T, err error) {
	if err != nil {
		t.Fatalf("error: %v", err)
	}
}

// Basic test of proc reading: does AllProcs return at least two procs, one of which is us.
func TestAllProcs(t *testing.T) {
	procs := allprocs("/proc")
	count := 0
	for procs.Next() {
		count++
		if procs.GetPid() != os.Getpid() {
			continue
		}
		procid, err := procs.GetProcID()
		noerr(t, err)
		if procid.Pid != os.Getpid() {
			t.Errorf("got %d, want %d", procid.Pid, os.Getpid())
		}
		static, err := procs.GetStatic()
		noerr(t, err)
		if static.ParentPid != os.Getppid() {
			t.Errorf("got %d, want %d", static.ParentPid, os.Getppid())
		}
		metrics, _, err := procs.GetMetrics()
		noerr(t, err)
		if metrics.ResidentBytes == 0 {
			t.Errorf("got 0 bytes resident, want nonzero")
		}
		// All Go programs have multiple threads.
		if metrics.NumThreads < 2 {
			t.Errorf("got %d threads, want >1", metrics.NumThreads)
		}
		var zstates States
		if metrics.States == zstates {
			t.Errorf("got empty states")
		}
		threads, err := procs.GetThreads()
		if len(threads) < 2 {
			t.Errorf("got %d thread details, want >1", len(threads))
		}
	}
	err := procs.Close()
	noerr(t, err)
	if count == 0 {
		t.Errorf("got %d, want 0", count)
	}
}

// Test that we can observe the absence of a child process before it spawns and after it exits,
// and its presence during its lifetime.
func TestAllProcsSpawn(t *testing.T) {
	childprocs := func() []IDInfo {
		found := []IDInfo{}
		procs := allprocs("/proc")
		mypid := os.Getpid()
		for procs.Next() {
			procid, err := procs.GetProcID()
			if err != nil {
				continue
			}
			static, err := procs.GetStatic()
			if err != nil {
				continue
			}
			if static.ParentPid == mypid {
				found = append(found, IDInfo{procid, static, Metrics{}, nil})
			}
		}
		err := procs.Close()
		if err != nil {
			t.Fatalf("error closing procs iterator: %v", err)
		}
		return found
	}

	foundcat := func(procs []IDInfo) bool {
		for _, proc := range procs {
			if proc.Name == "cat" {
				return true
			}
		}
		return false
	}

	if foundcat(childprocs()) {
		t.Errorf("found cat before spawning it")
	}

	cmd := exec.Command("/bin/cat")
	wc, err := cmd.StdinPipe()
	noerr(t, err)
	err = cmd.Start()
	noerr(t, err)

	if !foundcat(childprocs()) {
		t.Errorf("didn't find cat after spawning it")
	}

	err = wc.Close()
	noerr(t, err)
	err = cmd.Wait()
	noerr(t, err)

	if foundcat(childprocs()) {
		t.Errorf("found cat after exit")
	}
}

func TestIterator(t *testing.T) {
	p1 := newProc(1, "p1", Metrics{})
	p2 := newProc(2, "p2", Metrics{})
	want := []IDInfo{p1, p2}
	pis := procInfoIter(want...)
	got, err := consumeIter(pis)
	noerr(t, err)
	if diff := cmp.Diff(got, want); diff != "" {
		t.Errorf("procs differs: (-got +want)\n%s", diff)
	}
}

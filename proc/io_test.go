package proc

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newIOFixture(t *testing.T) (*FS, string, string) {
	t.Helper()
	dir := t.TempDir()
	writeProcFixture(t, dir, "1077936128")
	pdir := filepath.Join(dir, "14804")
	worker := filepath.Join(pdir, "task", "14805")
	for _, task := range []string{filepath.Join(pdir, "task", "14804"), worker} {
		noerr(t, os.MkdirAll(task, 0o755))
		for _, file := range []string{"stat", "status", "io", "wchan"} {
			data, err := os.ReadFile(filepath.Join(pdir, file))
			noerr(t, err)
			if file == "stat" && task == worker {
				data = []byte(strings.Replace(string(data), "(process-exporte)", "(worker)", 1))
			}
			noerr(t, os.WriteFile(filepath.Join(task, file), data, 0o644))
		}
	}
	fs, err := NewFS(dir, false)
	noerr(t, err)
	return fs, pdir, worker
}

func TestIOBaselines(t *testing.T) {
	fs, pdir, worker := newIOFixture(t)
	names := newNamer("process-exporte")
	g := NewGrouper(names, true, true, true, 0, false, false)
	write := func(path string, read, written int) {
		t.Helper()
		data := fmt.Sprintf("rchar: 0\nwchar: 0\nsyscr: 0\nsyscw: 0\nread_bytes: %d\nwrite_bytes: %d\ncancelled_write_bytes: 0\n", read, written)
		noerr(t, os.WriteFile(filepath.Join(path, "io"), []byte(data), 0o644))
	}
	type bytes struct{ read, written uint64 }
	check := func(partial int, wantProc, wantWorker bytes) {
		t.Helper()
		errs, groups, err := g.Update(fs.AllProcs())
		noerr(t, err)
		group := groups["process-exporte"]
		if errs != (CollectErrors{Partial: partial}) || group.Procs != 1 || len(group.Threads) != 2 {
			t.Fatalf("errors %+v, group %+v", errs, group)
		}
		if got := (bytes{group.ReadBytes, group.WriteBytes}); got != wantProc {
			t.Errorf("process I/O: got %v, want %v", got, wantProc)
		}
		for _, thread := range group.Threads {
			if thread.Name == "worker" {
				if got := (bytes{thread.ReadBytes, thread.WriteBytes}); got != wantWorker {
					t.Errorf("worker I/O: got %v, want %v", got, wantWorker)
				}
				return
			}
		}
		t.Fatal("missing worker")
	}

	write(pdir, 100, 200)
	noerr(t, os.Remove(filepath.Join(worker, "io")))
	check(1, bytes{}, bytes{})
	noerr(t, os.Remove(filepath.Join(pdir, "io")))
	write(worker, 40, 50) // first readable worker sample
	check(1, bytes{}, bytes{})
	write(worker, 45, 54)
	check(1, bytes{}, bytes{5, 4})
	write(pdir, 130, 220)
	noerr(t, os.WriteFile(filepath.Join(worker, "io"), []byte("truncated"), 0o644))
	check(1, bytes{30, 20}, bytes{5, 4})
	write(worker, 48, 60)
	write(pdir, 0, 225) // valid reset, not a missing read
	check(0, bytes{30, 25}, bytes{8, 10})
	write(pdir, 6, 228)
	write(worker, 49, 2)
	check(0, bytes{36, 28}, bytes{9, 10})

	// A gap while ungrouped must not be billed to the group on return.
	delete(names, "process-exporte")
	noerr(t, os.Remove(filepath.Join(pdir, "io")))
	_, _, err := g.Update(fs.AllProcs())
	noerr(t, err)
	names["process-exporte"] = struct{}{}
	write(pdir, 80, 320)
	check(0, bytes{36, 28}, bytes{9, 10})
}

func TestSkipTaskIOWithoutThreadMetrics(t *testing.T) {
	fs, pdir, worker := newIOFixture(t)
	noerr(t, os.Remove(filepath.Join(pdir, "task", "14804", "io")))
	noerr(t, os.Remove(filepath.Join(worker, "io")))
	noerr(t, os.WriteFile(filepath.Join(worker, "wchan"), []byte("poll"), 0o644))

	names := newNamer("process-exporte")
	g := NewGrouper(names, true, false, true, 0, false, false)
	scrape := func(switches, partial int) Group {
		t.Helper()
		status := fmt.Sprintf("voluntary_ctxt_switches:\t%d\n", switches)
		noerr(t, os.WriteFile(filepath.Join(worker, "status"), []byte(status), 0o644))
		errs, groups, err := g.Update(fs.AllProcs())
		noerr(t, err)
		if errs != (CollectErrors{Partial: partial}) {
			t.Fatalf("errors %+v, want %d partial", errs, partial)
		}
		return groups["process-exporte"]
	}
	scrape(10, 0)
	delete(names, "process-exporte")
	scrape(20, 0) // Keep worker baselines while temporarily ungrouped.
	names["process-exporte"] = struct{}{}
	got := scrape(23, 0)
	if got.CtxSwitchVoluntary != 3 || got.Sleeping != 2 || got.Wchans["poll"] != 1 {
		t.Fatalf("unexpected group after rejoining: %+v", got)
	}

	// Process I/O is still required for group counters.
	noerr(t, os.Remove(filepath.Join(pdir, "io")))
	scrape(24, 1)
}

package proc

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTrackerReadGap(t *testing.T) {
	for _, file := range []string{"stat", "status", "limits"} {
		t.Run(file, func(t *testing.T) {
			fs, dir, _ := newIOFixture(t)
			tr := NewTracker(newNamer("process-exporte"), true, true, 0, false)
			// A process discovered after startup contributes its initial counters once.
			tr.firstUpdateAt = time.Unix(0, 0)
			_, first, err := tr.Update(fs.AllProcs())
			noerr(t, err)
			if len(first) != 1 || first[0].Latest.ReadBytes == 0 {
				t.Fatalf("initial sample: %+v", first)
			}
			path := filepath.Join(dir, file)
			noerr(t, os.Rename(path, path+".saved"))
			noerr(t, os.Mkdir(path, 0o755))
			errs, gap, err := tr.Update(fs.AllProcs())
			noerr(t, err)
			if len(gap) != 0 || errs.Read != 1 {
				t.Errorf("unreadable %s: errors %+v, updates %+v", file, errs, gap)
			}
			noerr(t, os.Remove(path))
			noerr(t, os.Rename(path+".saved", path))
			_, next, err := tr.Update(fs.AllProcs())
			noerr(t, err)
			if len(next) != 1 || next[0].Latest != (Delta{}) {
				t.Fatalf("unchanged process counted again: %+v", next)
			}
			_, _, err = tr.Update(procInfoIter())
			noerr(t, err)
			if len(tr.tracked) != 0 || len(tr.procIds) != 0 {
				t.Fatal("exited process still tracked")
			}
		})
	}
}

func TestTrackerFailedScanKeepsBaselines(t *testing.T) {
	type cursor struct{ Iter }
	tr := NewTracker(newNamer("app"), true, false, 0, false)
	info := piinfot(1, "app", Counts{}, Memory{}, Filedesc{}, []Thread{
		{ThreadID: ThreadID{Pid: 1}}, {ThreadID: ThreadID{Pid: 2}, ThreadName: "worker"},
	})
	for _, read := range []uint64{100, 110, 125} {
		info.ReadBytes = read
		info.Threads[1].ReadBytes = read
		iter := procInfoIter(info)
		if read == 110 {
			iter.err = errors.New("incomplete scan")
		}
		_, updates, err := tr.Update(cursor{iter})
		if iter.err != nil {
			if err == nil || len(updates) != 0 {
				t.Fatal("failed scan published updates")
			}
			continue
		}
		noerr(t, err)
		if len(updates) != 1 || len(updates[0].Threads) != 2 {
			t.Fatalf("missing updates: %+v", updates)
		}
		u := updates[0]
		if u.Latest.ReadBytes != read-100 || u.Threads[0].Latest.ReadBytes+u.Threads[1].Latest.ReadBytes != read-100 {
			t.Fatalf("want %d bytes since last successful scan: %+v", read-100, u)
		}
	}
}

func TestTrackerRetriesAncestry(t *testing.T) {
	for _, file := range []string{"stat", "status", "limits"} {
		t.Run(file, func(t *testing.T) {
			fs, parent, _ := newFamilyFixture(t)
			tr := NewTracker(newNamer("parent"), true, false, 0, false)
			path := filepath.Join(parent, file)
			noerr(t, os.Rename(path, path+".saved"))
			noerr(t, os.Mkdir(path, 0o755))
			errs, updates, err := tr.Update(fs.AllProcs())
			noerr(t, err)
			if len(updates) != 0 || errs.Read != 1 {
				t.Fatalf("unreadable parent: errors %+v, updates %+v", errs, updates)
			}
			noerr(t, os.Remove(path))
			noerr(t, os.Rename(path+".saved", path))
			_, updates, err = tr.Update(fs.AllProcs())
			noerr(t, err)
			if len(updates) != 2 || updates[0].GroupName != "parent" || updates[1].GroupName != "parent" {
				t.Fatalf("missing child after parent recovered: %+v", updates)
			}
		})
	}
}

func TestTrackerReadGapOutsideGroup(t *testing.T) {
	fs, dir, _ := newIOFixture(t)
	names := newNamer("process-exporte")
	tr := NewTracker(names, true, true, 0, false)
	tr.firstUpdateAt = time.Unix(0, 0)
	_, _, err := tr.Update(fs.AllProcs())
	noerr(t, err)
	delete(names, "process-exporte")
	_, _, err = tr.Update(fs.AllProcs())
	noerr(t, err)
	status := filepath.Join(dir, "status")
	noerr(t, os.Rename(status, status+".saved"))
	_, _, err = tr.Update(fs.AllProcs())
	noerr(t, err)
	noerr(t, os.Rename(status+".saved", status))
	names["process-exporte"] = struct{}{}
	noerr(t, os.WriteFile(filepath.Join(dir, "status"), []byte("voluntary_ctxt_switches:\t200\n"), 0o644))
	_, updates, err := tr.Update(fs.AllProcs())
	noerr(t, err)
	if len(updates) != 1 || updates[0].Latest != (Delta{}) {
		t.Fatalf("charged unobserved work to a group: %+v", updates)
	}
}

func TestCounterDecreases(t *testing.T) {
	before := Counts{CPUUserTime: 3, CPUSystemTime: 2, MajorPageFaults: 9, MinorPageFaults: 12}
	after := Counts{CPUUserTime: 1, CPUSystemTime: 4, MajorPageFaults: 3, MinorPageFaults: 14}
	if got := after.Sub(before); got != (Delta{CPUSystemTime: 2, MinorPageFaults: 2}) {
		t.Errorf("user time or major faults decreased: %+v", got)
	}
	if got := before.Sub(after); got != (Delta{CPUUserTime: 2, MajorPageFaults: 6}) {
		t.Errorf("system time or minor faults decreased: %+v", got)
	}
}

func TestIncompleteTaskScans(t *testing.T) {
	fs, dir, worker := newIOFixture(t)
	tr := NewTracker(newNamer("process-exporte"), true, false, 0, false)
	scrape := func(want int) {
		t.Helper()
		_, updates, err := tr.Update(fs.AllProcs())
		noerr(t, err)
		if len(updates) != 1 || updates[0].Latest.CtxSwitchVoluntary != 0 {
			t.Fatalf("unexpected context switches: %+v", updates)
		}
		for _, p := range tr.tracked {
			if got := len(p.threads); got != want {
				t.Fatalf("retained %d task baselines, want %d", got, want)
			}
		}
	}
	// stat says seven threads, but only two tasks are listed.
	scrape(2)
	status := filepath.Join(worker, "status")
	noerr(t, os.Rename(status, status+".saved"))
	scrape(2) // The worker is listed but unreadable.
	noerr(t, os.Rename(status+".saved", status))
	scrape(2)
	noerr(t, os.WriteFile(status, []byte("voluntary_ctxt_switches:\t0\n"), 0o644))
	noerr(t, os.Rename(worker, filepath.Join(dir, "task", "14806")))
	scrape(2) // Only the new TID and the leader remain.
}

func TestMalformedProcessFiles(t *testing.T) {
	for _, tc := range []struct{ file, content string }{
		{"stat", "14804 (incomplete)"},
		{"status", "Uid:\t1\t2\t3\t4\t5\n"},
		{"status", "Gid:\t1\t2\t3\t4\t5\n"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			fs, dir, _ := newIOFixture(t)
			noerr(t, os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.content), 0o644))
			tr := NewTracker(newNamer("process-exporte"), true, true, 0, false)
			errs, updates, err := tr.Update(fs.AllProcs())
			noerr(t, err)
			if len(updates) != 0 || errs.Read != 1 {
				t.Fatalf("malformed %s: errors %+v, updates %+v", tc.file, errs, updates)
			}
		})
	}
}

func TestMalformedThreadStatus(t *testing.T) {
	fs, dir, _ := newIOFixture(t)
	path := filepath.Join(dir, "task", "14804", "status")
	noerr(t, os.WriteFile(path, []byte("Uid:\t1\t2\t3\t4\t5\n"), 0o644))
	tr := NewTracker(newNamer("process-exporte"), true, false, 0, false)
	for range 2 {
		errs, updates, err := tr.Update(fs.AllProcs())
		noerr(t, err)
		if errs != (CollectErrors{Partial: 1}) || len(updates) != 1 {
			t.Fatalf("malformed leader status: errors %+v, updates %+v", errs, updates)
		}
		u := updates[0]
		if len(u.Threads) != 1 || u.Threads[0].ThreadName != "worker" || u.Latest != (Delta{}) {
			t.Fatalf("expected just the unchanged worker: %+v", u)
		}
	}
}

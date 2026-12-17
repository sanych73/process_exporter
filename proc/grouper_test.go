package proc

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
)

type grouptest struct {
	grouper *Grouper
	procs   Iter
	want    GroupByName
}

//func (gt grouptest) run(c *C) {
//	_, err := gt.grouper.Update(gt.procs)
//	c.Assert(err, IsNil)
//
//	got := gt.grouper.curgroups()
//	c.Check(got, DeepEquals, gt.want, Commentf("diff %s", pretty.Compare(got, gt.want)))
//}

func rungroup(t *testing.T, gr *Grouper, procs Iter) GroupByName {
	_, groups, err := gr.Update(procs)
	if err != nil {
		t.Fatalf("group.Update error: %v", err)
	}

	return groups
}

// TestGrouperBasic tests core Update/curgroups functionality on single-proc
// groups: the grouper adds to counts and updates the other tracked metrics like
// Memory.
func TestGrouperBasic(t *testing.T) {
	p1, p2 := 1, 2
	n1, n2 := "g1", "g2"
	starttime := time.Unix(0, 0).UTC()

	tests := []struct {
		procs []IDInfo
		want  GroupByName
	}{
		{
			[]IDInfo{
				piinfost(p1, n1, Counts{1, 2, 3, 4, 5, 6, 0, 0}, Memory{ResidentBytes: 7, VirtualBytes: 8},
					Filedesc{4, 400}, 2, States{Other: 1}),
				piinfost(p2, n2, Counts{2, 3, 4, 5, 6, 7, 0, 0}, Memory{ResidentBytes: 8, VirtualBytes: 9},
					Filedesc{40, 400}, 3, States{Waiting: 1}),
			},
			GroupByName{
				"g1": Group{Counts{}, States{Other: 1}, msi{}, 1, Memory{ResidentBytes: 7, VirtualBytes: 8}, starttime,
					4, 0.01, 2, nil},
				"g2": Group{Counts{}, States{Waiting: 1}, msi{}, 1, Memory{ResidentBytes: 8, VirtualBytes: 9}, starttime,
					40, 0.1, 3, nil},
			},
		},
		{
			[]IDInfo{
				piinfost(p1, n1, Counts{2, 3, 4, 5, 6, 7, 0, 0},
					Memory{ResidentBytes: 6, VirtualBytes: 7}, Filedesc{100, 400}, 4, States{Zombie: 1}),
				piinfost(p2, n2, Counts{4, 5, 6, 7, 8, 9, 0, 0},
					Memory{ResidentBytes: 9, VirtualBytes: 8}, Filedesc{400, 400}, 2, States{Running: 1}),
			},
			GroupByName{
				"g1": Group{Counts{1, 1, 1, 1, 1, 1, 0, 0}, States{Zombie: 1}, msi{}, 1,
					Memory{ResidentBytes: 6, VirtualBytes: 7}, starttime, 100, 0.25, 4, nil},
				"g2": Group{Counts{2, 2, 2, 2, 2, 2, 0, 0}, States{Running: 1}, msi{}, 1,
					Memory{ResidentBytes: 9, VirtualBytes: 8}, starttime, 400, 1, 2, nil},
			},
		},
	}

	gr := NewGrouper(newNamer(n1, n2), false, false, false, 0, false, false)
	for i, tc := range tests {
		got := rungroup(t, gr, procInfoIter(tc.procs...))
		if diff := cmp.Diff(got, tc.want); diff != "" {
			t.Errorf("%d: curgroups differs: (-got +want)\n%s", i, diff)
		}
	}
}

// TestGrouperProcJoin tests the appearance of a new process in a group,
// and that all procs metrics contribute to a group.
func TestGrouperProcJoin(t *testing.T) {
	p1, p2 := 1, 2
	n1, n2 := "g1", "g1"
	starttime := time.Unix(0, 0).UTC()

	tests := []struct {
		procs []IDInfo
		want  GroupByName
	}{
		{
			[]IDInfo{
				piinfo(p1, n1, Counts{1, 2, 3, 4, 5, 6, 0, 0}, Memory{ResidentBytes: 3, VirtualBytes: 4}, Filedesc{4, 400}, 2),
			},
			GroupByName{
				"g1": Group{Counts{}, States{}, msi{}, 1, Memory{ResidentBytes: 3, VirtualBytes: 4}, starttime, 4, 0.01, 2, nil},
			},
		}, {
			// The counts for pid2 won't be factored into the total yet because we only add
			// to counts starting with the second time we see a proc. Memory and FDs are
			// affected though.
			[]IDInfo{
				piinfost(p1, n1, Counts{3, 4, 5, 6, 7, 8, 0, 0},
					Memory{ResidentBytes: 3, VirtualBytes: 4, USSBytes: 2}, Filedesc{4, 400}, 2, States{Running: 1}),
				piinfost(p2, n2, Counts{1, 1, 1, 1, 1, 1, 0, 0},
					Memory{ResidentBytes: 1, VirtualBytes: 2, USSBytes: 1}, Filedesc{40, 400}, 3, States{Sleeping: 1}),
			},
			GroupByName{
				"g1": Group{Counts{2, 2, 2, 2, 2, 2, 0, 0}, States{Running: 1, Sleeping: 1}, msi{}, 2,
					Memory{ResidentBytes: 4, VirtualBytes: 6, USSBytes: 3}, starttime, 44, 0.1, 5, nil},
			},
		}, {
			[]IDInfo{
				piinfost(p1, n1, Counts{4, 5, 6, 7, 8, 9, 0, 0},
					Memory{ResidentBytes: 1, VirtualBytes: 5}, Filedesc{4, 400}, 2, States{Running: 1}),
				piinfost(p2, n2, Counts{2, 2, 2, 2, 2, 2, 0, 0},
					Memory{ResidentBytes: 2, VirtualBytes: 4}, Filedesc{40, 400}, 3, States{Running: 1}),
			},
			GroupByName{
				"g1": Group{Counts{4, 4, 4, 4, 4, 4, 0, 0}, States{Running: 2}, msi{}, 2,
					Memory{ResidentBytes: 3, VirtualBytes: 9}, starttime, 44, 0.1, 5, nil},
			},
		},
	}

	gr := NewGrouper(newNamer(n1), false, false, false, 0, false, false)
	for i, tc := range tests {
		got := rungroup(t, gr, procInfoIter(tc.procs...))
		if diff := cmp.Diff(got, tc.want); diff != "" {
			t.Errorf("%d: curgroups differs: (-got +want)\n%s", i, diff)
		}
	}
}

// TestGrouperNonDecreasing tests the disappearance of a process.  Its previous
// contribution to the counts should not go away when that happens if removeEmptyGroups is false.
func TestGrouperNonDecreasing(t *testing.T) {
	p1, p2 := 1, 2
	n1, n2 := "g1", "g1"
	starttime := time.Unix(0, 0).UTC()

	tests := []struct {
		procs []IDInfo
		want  GroupByName
	}{
		{
			[]IDInfo{
				piinfo(p1, n1, Counts{3, 4, 5, 6, 7, 8, 0, 0}, Memory{ResidentBytes: 3, VirtualBytes: 4}, Filedesc{4, 400}, 2),
				piinfo(p2, n2, Counts{1, 1, 1, 1, 1, 1, 0, 0}, Memory{ResidentBytes: 1, VirtualBytes: 2}, Filedesc{40, 400}, 3),
			},
			GroupByName{
				"g1": Group{Counts{}, States{}, msi{}, 2, Memory{ResidentBytes: 4, VirtualBytes: 6}, starttime, 44, 0.1, 5, nil},
			},
		}, {
			[]IDInfo{
				piinfo(p1, n1, Counts{4, 5, 6, 7, 8, 9, 0, 0}, Memory{ResidentBytes: 1, VirtualBytes: 5}, Filedesc{4, 400}, 2),
			},
			GroupByName{
				"g1": Group{Counts{1, 1, 1, 1, 1, 1, 0, 0}, States{}, msi{}, 1, Memory{ResidentBytes: 1, VirtualBytes: 5}, starttime, 4, 0.01, 2, nil},
			},
		}, {
			[]IDInfo{},
			GroupByName{
				"g1": Group{Counts{1, 1, 1, 1, 1, 1, 0, 0}, States{}, nil, 0, Memory{}, time.Time{}, 0, 0, 0, nil},
			},
		},
	}

	gr := NewGrouper(newNamer(n1), false, false, false, 0, false, false)
	for i, tc := range tests {
		got := rungroup(t, gr, procInfoIter(tc.procs...))
		if diff := cmp.Diff(got, tc.want); diff != "" {
			t.Errorf("%d: curgroups differs: (-got +want)\n%s", i, diff)
		}
	}
}

// TestGrouperNonDecreasing tests the disappearance of a process.
// We want the group to disappear if removeEmptyGroups is true.
func TestGrouperRemoveEmptyGroups(t *testing.T) {
	p1, p2 := 1, 2
	n1, n2 := "g1", "g2"
	starttime := time.Unix(0, 0).UTC()

	tests := []struct {
		procs []IDInfo
		want  GroupByName
	}{
		{
			[]IDInfo{
				piinfo(p1, n1, Counts{3, 4, 5, 6, 7, 8, 0, 0}, Memory{ResidentBytes: 3, VirtualBytes: 4}, Filedesc{4, 400}, 2),
				piinfo(p2, n2, Counts{1, 1, 1, 1, 1, 1, 0, 0}, Memory{ResidentBytes: 1, VirtualBytes: 2}, Filedesc{40, 400}, 3),
			},
			GroupByName{
				n1: Group{Counts{}, States{}, msi{}, 1, Memory{ResidentBytes: 3, VirtualBytes: 4}, starttime, 4, 0.01, 2, nil},
				n2: Group{Counts{}, States{}, msi{}, 1, Memory{ResidentBytes: 1, VirtualBytes: 2}, starttime, 40, 0.1, 3, nil},
			},
		}, {
			[]IDInfo{
				piinfo(p1, n1, Counts{4, 5, 6, 7, 8, 9, 0, 0}, Memory{ResidentBytes: 1, VirtualBytes: 5}, Filedesc{4, 400}, 2),
			},
			GroupByName{
				n1: Group{Counts{1, 1, 1, 1, 1, 1, 0, 0}, States{}, msi{}, 1, Memory{ResidentBytes: 1, VirtualBytes: 5}, starttime, 4, 0.01, 2, nil},
			},
		}, {
			[]IDInfo{},
			GroupByName{},
		},
	}

	gr := NewGrouper(newNamer(n1, n2), false, false, false, 0, false, true)
	for i, tc := range tests {
		got := rungroup(t, gr, procInfoIter(tc.procs...))
		if diff := cmp.Diff(got, tc.want); diff != "" {
			t.Errorf("%d: curgroups differs: (-got +want)\n%s", i, diff)
		}
	}
}

func TestGrouperWaitChannels(t *testing.T) {
	const pid = 10
	leader := Thread{ThreadID: ThreadID{Pid: pid}, Wchan: "futex"}
	worker := Thread{ThreadID: ThreadID{Pid: pid + 1}, Wchan: "poll"}
	peer := Thread{ThreadID: ThreadID{Pid: pid + 2}, Wchan: "futex"}
	for _, tc := range []struct {
		name    string
		process string
		threads []Thread
		want    msi
	}{
		{"single task", "futex", nil, msi{"futex": 1}},
		{"leader and worker", "futex", []Thread{worker, leader}, msi{"futex": 1, "poll": 1}},
		{"shared channel", "futex", []Thread{leader, peer}, msi{"futex": 2}},
		{"leader changed channel", "sleep", []Thread{leader, worker}, msi{"sleep": 1, "poll": 1}},
		{"task fallback", "", []Thread{leader, worker}, msi{"futex": 1, "poll": 1}},
		{"only worker readable", "futex", []Thread{worker}, msi{"futex": 1, "poll": 1}},
		{"invalid UTF-8", "a\xff", []Thread{{ThreadID: ThreadID{Pid: pid + 1}, Wchan: "a\xfe"}}, msi{"a\uFFFD": 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGrouper(newNamer("app"), true, true, false, 0, false, false)
			p := newProcStart(pid, "app", 1)
			p.Wchan, p.Threads = tc.process, tc.threads
			group := rungroup(t, g, procInfoIter(p))["app"]
			if diff := cmp.Diff(map[string]int(tc.want), group.Wchans); diff != "" {
				t.Errorf("wait channels (-want +got):\n%s", diff)
			}
		})
	}
}

func TestGrouperWithoutThreadMetrics(t *testing.T) {
	g := NewGrouper(newNamer("app"), true, false, false, 0, false, false)
	p := piinfot(1, "app", Counts{CtxSwitchVoluntary: 10}, Memory{}, Filedesc{1, 2}, []Thread{
		{ThreadID: ThreadID{Pid: 1}, ThreadName: "main", Wchan: "poll"},
		{ThreadID: ThreadID{Pid: 2}, ThreadName: "worker", Wchan: "futex", States: States{Waiting: 1},
			Counts: Counts{CtxSwitchVoluntary: 20, CtxSwitchNonvoluntary: 4}},
	})
	p.Sleeping = 1
	rungroup(t, g, procInfoIter(p))
	p.CtxSwitchVoluntary += 2
	p.Threads[0].CtxSwitchVoluntary += 2
	p.Threads[1].CtxSwitchVoluntary += 3
	p.Threads[1].CtxSwitchNonvoluntary++
	got := rungroup(t, g, procInfoIter(p))["app"]
	want := Group{
		Procs: 1, NumThreads: 2, OldestStartTime: p.StartTime, OpenFDs: 1, WorstFDratio: 0.5,
		Counts: Counts{CtxSwitchVoluntary: 5, CtxSwitchNonvoluntary: 1},
		States: States{Sleeping: 1, Waiting: 1},
		Wchans: map[string]int{"poll": 1, "futex": 1},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("group without thread metrics (-want +got):\n%s", diff)
	}
}

func TestGrouperThreads(t *testing.T) {
	p, n, tm := 1, "g1", time.Unix(0, 0).UTC()

	tests := []struct {
		proc IDInfo
		want GroupByName
	}{
		{
			piinfot(p, n, Counts{}, Memory{}, Filedesc{1, 1}, []Thread{
				{ThreadID(ID{p, 0}), "t1", Counts{1, 2, 3, 4, 5, 6, 0, 0}, "", States{}},
				{ThreadID(ID{p + 1, 0}), "t2", Counts{1, 1, 1, 1, 1, 1, 0, 0}, "", States{}},
			}),
			GroupByName{
				"g1": Group{Counts{}, States{}, msi{}, 1, Memory{}, tm, 1, 1, 2, []Threads{
					Threads{"t1", 1, Counts{}},
					Threads{"t2", 1, Counts{}},
				}},
			},
		}, {
			piinfot(p, n, Counts{}, Memory{}, Filedesc{1, 1}, []Thread{
				{ThreadID(ID{p, 0}), "t1", Counts{2, 3, 4, 5, 6, 7, 0, 0}, "", States{}},
				{ThreadID(ID{p + 1, 0}), "t2", Counts{2, 2, 2, 2, 2, 2, 0, 0}, "", States{}},
				{ThreadID(ID{p + 2, 0}), "t2", Counts{1, 1, 1, 1, 1, 1, 0, 0}, "", States{}},
			}),
			GroupByName{
				"g1": Group{Counts{}, States{}, msi{}, 1, Memory{}, tm, 1, 1, 3, []Threads{
					Threads{"t1", 1, Counts{1, 1, 1, 1, 1, 1, 0, 0}},
					Threads{"t2", 2, Counts{1, 1, 1, 1, 1, 1, 0, 0}},
				}},
			},
		}, {
			piinfot(p, n, Counts{}, Memory{}, Filedesc{1, 1}, []Thread{
				{ThreadID(ID{p + 1, 0}), "t2", Counts{4, 4, 4, 4, 4, 4, 0, 0}, "", States{}},
				{ThreadID(ID{p + 2, 0}), "t2", Counts{2, 3, 4, 5, 6, 7, 0, 0}, "", States{}},
			}),
			GroupByName{
				"g1": Group{Counts{}, States{}, msi{}, 1, Memory{}, tm, 1, 1, 2, []Threads{
					Threads{"t2", 2, Counts{4, 5, 6, 7, 8, 9, 0, 0}},
				}},
			},
		},
	}

	opts := cmpopts.SortSlices(lessThreads)
	gr := NewGrouper(newNamer(n), false, true, false, 0, false, false)
	for i, tc := range tests {
		got := rungroup(t, gr, procInfoIter(tc.proc))
		if diff := cmp.Diff(got, tc.want, opts); diff != "" {
			t.Errorf("%d: curgroups differs: (-got +want)\n%s", i, diff)
		}
	}
}

func TestGrouperNormalizesGroupNames(t *testing.T) {
	const (
		truncated  = "worker\xe2\x82"
		normalized = "worker\uFFFD"
		valid      = "café"
	)
	g := NewGrouper(newNamer(truncated, normalized, valid), true, false, true, 0, false, false)
	parent := newProcStart(1, truncated, 1)
	child := newProcParent(2, "child", 1)
	peer := newProcStart(3, normalized, 1)

	for i, tc := range []struct {
		parentName string
		processes  int
		readBytes  uint64
	}{
		{truncated, 3, 0}, // The child inherits; the peer matches independently.
		{truncated, 3, 30},
		{valid, 1, 40}, // Parent and child move together.
		{truncated, 3, 70},
	} {
		parent.Static.Name = tc.parentName
		parent.ReadBytes = 100 + 10*uint64(i)
		child.ReadBytes = parent.ReadBytes
		peer.ReadBytes = parent.ReadBytes
		groups := rungroup(t, g, procInfoIter(child, peer, parent))
		if _, ok := groups[truncated]; ok {
			t.Fatalf("scrape %d: raw group name %q escaped normalization", i, truncated)
		}
		group := groups[normalized]
		if group.Procs != tc.processes || group.ReadBytes != tc.readBytes {
			t.Fatalf("scrape %d: %q has %d processes and %d read bytes, want %d and %d",
				i, normalized, group.Procs, group.ReadBytes, tc.processes, tc.readBytes)
		}
		if tc.parentName == valid && (groups[valid].Procs != 2 || groups[valid].ReadBytes != 20) {
			t.Fatalf("scrape %d: unexpected group for valid UTF-8 name %q: %+v", i, valid, groups[valid])
		}
	}
}

func TestGrouperNormalizesThreadNames(t *testing.T) {
	const (
		groupName      = "workers"
		normalizedName = "worker\uFFFD"
		validName      = "worker\u00e9"
	)

	gr := NewGrouper(newNamer(groupName), false, true, false, 0, false, false)
	opts := cmpopts.SortSlices(lessThreads)
	for _, cpuTime := range []float64{0, 1, 2} {
		threadCounts := Counts{CPUUserTime: cpuTime}
		proc := piinfot(1, groupName, Counts{}, Memory{}, Filedesc{1, 1}, []Thread{
			{ThreadID: ThreadID(ID{1, 0}), ThreadName: "worker\xff", Counts: threadCounts},
			{ThreadID: ThreadID(ID{2, 0}), ThreadName: normalizedName, Counts: threadCounts},
			{ThreadID: ThreadID(ID{3, 0}), ThreadName: validName, Counts: threadCounts},
		})
		got := rungroup(t, gr, procInfoIter(proc))[groupName].Threads
		want := []Threads{
			{Name: normalizedName, NumThreads: 2, Counts: Counts{CPUUserTime: 2 * cpuTime}},
			{Name: validName, NumThreads: 1, Counts: threadCounts},
		}
		if diff := cmp.Diff(want, got, opts); diff != "" {
			t.Errorf("scrape %v: threads differ (-want +got):\n%s", cpuTime, diff)
		}
	}
}

func TestGrouperRechecksAncestry(t *testing.T) {
	g := NewGrouper(newNamer("before", "after", "independent"), true, false, true, 0, false, false)
	children := []IDInfo{
		newProcParent(3, "grandchild", 2),
		newProcParent(2, "child", 1),
		newProcParent(4, "independent", 1),
	}
	parent := newProcStart(1, "before", 1)

	type groupSample struct {
		processes int
		readBytes uint64
	}
	for i, tc := range []struct {
		name       string
		parentName string
		newChild   bool
		before     groupSample
		after      groupSample
	}{
		{name: "baseline", parentName: "before", before: groupSample{processes: 3}},
		{name: "steady", parentName: "before", before: groupSample{processes: 3, readBytes: 30}},
		{name: "renamed", parentName: "after", newChild: true, before: groupSample{readBytes: 30}, after: groupSample{processes: 4, readBytes: 30}},
		{name: "unmatched", parentName: "other", before: groupSample{readBytes: 30}, after: groupSample{readBytes: 30}},
		{name: "matched again", parentName: "before", before: groupSample{processes: 4, readBytes: 70}, after: groupSample{readBytes: 30}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.newChild {
				children = append(children, newProcParent(5, "new child", 1))
			}
			parent.Static.Name = tc.parentName
			procs := append(children, parent)
			for j := range procs {
				procs[j].Metrics.Counts.ReadBytes = 100 + 10*uint64(i)
			}
			groups := rungroup(t, g, procInfoIter(procs...))
			for name, want := range map[string]groupSample{
				"before":      tc.before,
				"after":       tc.after,
				"independent": {processes: 1, readBytes: 10 * uint64(i)},
			} {
				got := groups[name]
				if got.Procs != want.processes || got.ReadBytes != want.readBytes {
					t.Errorf("%s: got %d processes and %d read bytes, want %d and %d", name, got.Procs, got.ReadBytes, want.processes, want.readBytes)
				}
			}
		})
	}
}

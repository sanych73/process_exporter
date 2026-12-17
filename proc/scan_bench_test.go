package proc

import (
	"flag"
	"fmt"
	"testing"

	"github.com/sanych73/process_exporter/config"
)

var benchProcfs = flag.String("bench-procfs", "/proc", "procfs mount or snapshot for BenchmarkProcessScan")

// BenchmarkProcessScan measures a steady-state collection including directory
// enumeration and grouping, but excluding HTTP and Prometheus serialization.
func BenchmarkProcessScan(b *testing.B) {
	benchmarkProcessScan(b, true)
}

func BenchmarkProcessScanWithoutThreadMetrics(b *testing.B) {
	benchmarkProcessScan(b, false)
}

func benchmarkProcessScan(b *testing.B, trackThreads bool) {
	cfg, err := (config.MatcherRules{{Name: "{{.Comm}}", CmdlineRules: []string{".*"}}}).ToConfig()
	if err != nil {
		b.Fatal(err)
	}
	for _, smaps := range []bool{false, true} {
		b.Run(fmt.Sprintf("smaps=%t", smaps), func(b *testing.B) {
			fs, err := NewFS(*benchProcfs, false)
			if err != nil {
				b.Fatal(err)
			}
			fs.GatherSMaps = smaps
			g := NewGrouper(cfg.MatchNamers, true, trackThreads, false, 0, false, false)
			if _, _, err := g.Update(fs.AllProcs()); err != nil {
				b.Fatal(err)
			}
			var groups GroupByName
			var errs CollectErrors
			b.ReportAllocs()
			for b.Loop() {
				errs, groups, err = g.Update(fs.AllProcs())
				if err != nil {
					b.Fatal(err)
				}
			}
			var procs int
			var threads uint64
			for _, group := range groups {
				procs += group.Procs
				threads += group.NumThreads
			}
			if procs == 0 {
				b.Fatal("no processes collected")
			}
			b.ReportMetric(float64(procs), "last-scan-PIDs")
			b.ReportMetric(float64(threads), "last-scan-TIDs")
			b.ReportMetric(float64(errs.Partial+errs.Read), "last-scan-errors")
		})
	}
}

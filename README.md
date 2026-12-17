# process_exporter
Prometheus exporter that mines /proc to report on selected processes.

This project is maintained as a fork of [ncabatoff/process-exporter](https://github.com/ncabatoff/process-exporter) and distributed under the [MIT License](LICENSE).
The Linux packages, archives, and container image include the [distribution license notices](THIRD_PARTY_NOTICES) for Go and the linked libraries.

[release]: https://github.com/sanych73/process_exporter/releases
[container]: https://github.com/sanych73/process_exporter/pkgs/container/process_exporter

[![Release](https://img.shields.io/github/v/release/sanych73/process_exporter)][release]
[![CI](https://github.com/sanych73/process_exporter/actions/workflows/build.yml/badge.svg?branch=dev)](https://github.com/sanych73/process_exporter/actions/workflows/build.yml)

Some apps are impractical to instrument directly, either because you
don't control the code or they're written in a language that isn't easy to
instrument with Prometheus.  We must instead resort to mining /proc.

## Installation

Download a Linux package from [Releases][release] or use the [container image][container].
With Go installed on Linux, you can also build from the Go module.
Before the first version tag, `@latest` resolves to the default branch.

```sh
go install github.com/sanych73/process_exporter/cmd/process_exporter@latest
```

The Linux packages install the `process_exporter.service` systemd unit,
with startup flags in `/etc/default/process_exporter` and the default
configuration in `/etc/process_exporter/all.yaml`. The Debian package is
listed as `process-exporter`.

## Running

Usage:

```
  process_exporter [options] -config.path filename.yml
```

or via docker:

```
  docker run -d --rm -p 9256:9256 --privileged -v /proc:/host/proc -v "$PWD:/config" ghcr.io/sanych73/process_exporter:latest --procfs /host/proc -config.path /config/filename.yml
```

Important options (run `process_exporter --help` for the full list):

-children (default:true) makes it so that any process that otherwise
isn't part of its own group becomes part of the first group found (if any) when
walking the process tree upwards.  In other words, resource usage of
subprocesses is added to their parent's usage unless the subprocess identifies
as a different group name.

The exporter reads `smaps_rollup` (or `smaps`) only for processes assigned to
a group, including those that inherit a group. Processes outside all groups
are skipped even on the first scan. With `-recheck`, a previously grouped
process still needs counter samples while it can rejoin a group, but its
detailed memory metrics are not collected during that time.

-threads (default:true) means that metrics will be broken down by thread name
as well as group name.

-recheck (default:false) re-evaluates process matches on each scrape, including
processes already assigned to a group. With -children=true, processes without
a direct match can inherit their ancestor's current group. A process without
an eligible group stops contributing metrics until it matches again.
Use -recheck-with-time-limit to limit this behavior to a duration after each
process starts.
If a new child's group cannot be determined because its parent was unreadable,
the exporter retries on the next scan even when `-recheck` is disabled.

-procnames is intended as a quick alternative to using a config file.  Details
in the following section.

-remove-empty-groups (default:false) forget process groups with no processes.
This is particularly useful if you have some process groups that you expect will 
never return (e.g. if you have process groups named "scan-<scan-id>", and once 
the scan is completed no more process will ever run for that scan again).

To disable any of these options, use the `-option=false`.

## Configuration and group naming

To select and group the processes to monitor, either provide command-line
arguments or use a YAML configuration file.

The recommended option is to use a config file via -config.path, but for
convenience and backwards compatibility the -procnames/-namemapping options
exist as an alternative.

### Using a config file

The general format of the -config.path YAML file is a top-level
`process_names` section, containing a list of name matchers:

```
process_names:
  - matcher1
  - matcher2
  ...
  - matcherN
```

The default config shipped with the deb/rpm packages is:

```
process_names:
  - name: "{{.Comm}}"
    cmdline:
    - '.+'
```

A process may only belong to one group: even if multiple items would match, the
first one listed in the file wins.

(Side note: to avoid confusion with the cmdline YAML element, we'll refer to
the command-line arguments of a process `/proc/<pid>/cmdline` as the array
`argv[]`.)

#### Using a config file: group name

Each item in `process_names` gives a recipe for identifying and naming
processes.  The optional `name` tag defines a template to use to name
matching processes; if not specified, `name` defaults to `{{.ExeBase}}`.

Template variables available:
- `{{.Comm}}` contains the Linux task name from the second field of `/proc/<pid>/stat`.
- `{{.ExeBase}}` contains the basename of the executable
- `{{.ExeFull}}` contains the fully qualified path of the executable
- `{{.Username}}` contains the username of the effective user
- `{{.Matches}}` map contains all the matches resulting from applying cmdline regexps
- `{{.PID}}` contains the PID of the process.  Note that using PID means the group
  will only contain a single process.
- `{{.StartTime}}` contains the start time of the process.  This can be useful
  in conjunction with PID because PIDs get reused over time.
- `{{.Cgroups}}` contains the process's cgroups from `/proc/<pid>/cgroup`, if
  supported. This is useful for identifying the container a process belongs to.
  If a recheck cannot read the file, it uses the last known cgroups for that process.

Using `PID` or `StartTime` is discouraged: this is almost never what you want,
and is likely to result in high cardinality metrics which Prometheus will have
trouble with.

#### Using a config file: process selectors

Each item in `process_names` must contain one or more selectors (`comm`, `exe`
or `cmdline`); if more than one selector is present, they must all match.  Each
selector is a list of strings to match against a process's `comm`, `argv[0]`,
or in the case of `cmdline`, a regexp to apply to the command line.  The cmdline
regexp uses the [Go syntax](https://golang.org/pkg/regexp).

A process can change its `comm` and command-line argument values. Use these
selectors to group processes for monitoring.
[`proc_pid_comm(5)`](https://man7.org/linux/man-pages/man5/proc_pid_comm.5.html)
· [`proc_pid_cmdline(5)`](https://man7.org/linux/man-pages/man5/proc_pid_cmdline.5.html)

For `comm` and `exe`, the list of strings is an OR, meaning any process
matching any of the strings will be added to the item's group.

For `cmdline`, the list of regexes is an AND, meaning they all must match.  Any
capturing groups in a regexp must use the `?P<name>` option to assign a name to
the capture, which is used to populate `.Matches`.

Performance tip: give an exe or comm clause in addition to any cmdline
clause, so you avoid executing the regexp when the executable name doesn't
match.

```

process_names:
  # comm is the second field of /proc/<pid>/stat minus parens.
  # For userspace processes, Linux truncates the name to 15 bytes.
  - comm:
    - bash

  # exe is argv[0]. If no slashes, only basename of argv[0] need match.
  # If exe contains slashes, argv[0] must match exactly.
  - exe:
    - postgres
    - /usr/local/bin/prometheus

  # cmdline is a list of regexps applied to argv.
  # Each must match, and any captures are added to the .Matches map.
  - name: "{{.ExeFull}}:{{.Matches.Cfgfile}}"
    exe:
    - /usr/local/bin/process_exporter
    cmdline:
    - -config.path\s+(?P<Cfgfile>\S+)

```

Here's the config I use on my home machine:

```

process_names:
  - comm:
    - chromium-browse
    - bash
    - prometheus
    - gvim
  - exe:
    - /sbin/upstart
    cmdline:
    - --user
    name: upstart:-user

```

### Using -procnames/-namemapping instead of config.path

Every name in the procnames list becomes a process group. The default name of
a process is its `comm` value, the second field of `/proc/<pid>/stat`.
It usually starts as the executable basename.

If -namemapping isn't provided, every process with a comm value present
in -procnames is assigned to a group based on that name, and any other
processes are ignored.

The -namemapping option is a comma-separated list of alternating
name,regexp values. It allows assigning a name to a process based on a
combination of the process name and command line. For example, using

  -namemapping "python2,([^/]+)\.py,java,-jar\s+([^/]+).jar"

will make it so that each different python2 and java -jar invocation will be
tracked with distinct metrics. Processes whose remapped name is absent from
the procnames list will be ignored. On a Ubuntu Xenian machine being used as
a workstation, here's a good way of tracking resource usage for a few
different key user apps:

  process_exporter -namemapping "upstart,(--user)" \
    -procnames chromium-browse,bash,gvim,prometheus,process_exporter,upstart:-user

Since upstart --user is the parent process of the X11 session, this will
make all apps started by the user fall into the group named "upstart:-user",
unless they're one of the others named explicitly with -procnames, like gvim.

## Group Metrics

There's no meaningful way to name a process that will only ever name a single process, so process_exporter assumes that every metric will be attached
to a group of processes - not a
[process group](https://en.wikipedia.org/wiki/Process_group) in the technical
sense, just one or more processes that meet a configuration's specification
of what should be monitored and how to name it.

All these metrics start with `namedprocess_namegroup_` and have at minimum
the label `groupname`. Each run of invalid UTF-8 bytes in a group name is
replaced with `�` (U+FFFD) after matching. Processes whose resulting names
are identical contribute to the same group.

### num_procs gauge

Number of processes in this group.

### cpu_seconds_total counter

CPU usage based on /proc/[pid]/stat fields utime(14) and stime(15) i.e. user and system time. This is similar to the node\_exporter's `node_cpu_seconds_total`.

### read_bytes_total counter

Bytes read based on /proc/[pid]/io field read_bytes.  The man page
says

> Attempt to count the number of bytes which this process really did cause to be fetched from the storage layer.  This is accurate for block-backed filesystems.

but I would take it with a grain of salt.

Reading `/proc/[pid]/io` may require running as the process owner or as `root`
(see #137). If an I/O read fails, the process or thread contributes no bytes
for that scrape. When reads resume, both byte counters use the last successful
sample as their baseline. If there was no readable sample, the first successful
read establishes the baseline. A decrease resets only the affected counter.

### write_bytes_total counter

Bytes written based on /proc/[pid]/io field write_bytes.  As with
read_bytes, somewhat dubious.  May be useful for isolating which processes
are doing the most I/O, but probably not measuring just how much I/O is happening.

### major_page_faults_total counter

Number of major page faults based on /proc/[pid]/stat field majflt(12).

### minor_page_faults_total counter

Number of minor page faults based on /proc/[pid]/stat field minflt(10).

### context_switches_total counter

Number of context switches based on /proc/[pid]/status fields voluntary_ctxt_switches
and nonvoluntary_ctxt_switches.  The extra label `ctxswitchtype` can have two values:
`voluntary` and `nonvoluntary`.

### memory_bytes gauge

Number of bytes of memory used.  The extra label `memtype` can have three values:

*resident*: Field rss(24) from /proc/[pid]/stat, whose doc says:

> This is just the pages which count toward text, data, or stack space.  This does not include pages which have not been demand-loaded in, or which are swapped out.

*virtual*: Field vsize(23) from /proc/[pid]/stat, virtual memory size.

*swapped*: Field VmSwap from /proc/[pid]/status, translated from KB to bytes.

If smaps gathering is enabled, three additional values for `memtype` are added:

*proportionalResident*: Sum of "Pss" fields from /proc/[pid]/smaps, whose doc says:

> The "proportional set size" (PSS) of a process is the count of pages it has
> in memory, where each page is divided by the number of processes sharing it.

*proportionalSwapped*: Sum of "SwapPss" fields from /proc/[pid]/smaps

*uss*: Unique set size in bytes, calculated by summing the `Private_Clean` and `Private_Dirty` fields for all processes in the group.

### open_filedesc gauge

Number of file descriptors, based on counting how many entries are in the directory
/proc/[pid]/fd.

### worst_fd_ratio gauge

Worst ratio of open filedescs to filedesc limit, amongst all the procs in the
group. The limit is the fd soft limit based on /proc/[pid]/limits.

Normally Prometheus metrics ought to be as "basic" as possible (i.e. the raw
values rather than a derived ratio), but we use a ratio here because nothing
else makes sense. Suppose there are 10 procs in a given group, each with a
soft limit of 4096, and one of them has 4000 open fds and the others all have
40, their total fdcount is 4360 and total soft limit is 40960, so the ratio
is 1:10, but in fact one of the procs is about to run out of fds. With
worst_fd_ratio we're able to know this: in the above example it would be
0.97, rather than the 0.10 you'd see if you computed sum(open_filedesc) /
sum(limit_filedesc).

### oldest_start_time_seconds gauge

Epoch time (seconds since 1970/1/1) at which the oldest process in the group
started.  This is derived from field starttime(22) from /proc/[pid]/stat, added
to boot time to make it relative to epoch.

### num_threads gauge

Sum of number of threads of all process in the group.  Based on field num_threads(20)
from /proc/[pid]/stat.

### states gauge

Number of observed threads in the group in each state. The thread group leader
is counted once using field `state` (3) from `/proc/[pid]/stat`; other threads
are counted from `/proc/[pid]/task/[tid]/stat`. For a stable, fully readable
group, the sum across states equals `num_threads`. The two can differ if
threads start, exit, or cannot be read during a scrape.

The extra label `state` can have these values: `Running`, `Sleeping`, `Waiting`, `Zombie`, `Other`.

### threads_wchan gauge

Number of threads waiting on each reported kernel wait channel. The process
and its main thread represent the same task and count only once. Other
threads waiting on the same channel each contribute to its count.
Invalid UTF-8 in a wait channel is normalized before aggregation, as for
group and thread names.

## Group Thread Metrics

Use `-threads=false` to skip the breakdown by thread name and reads of
`/proc/[pid]/task/[tid]/io`. Skipped reads do not count as partial scrape
errors. Group I/O counters still come from `/proc/[pid]/io`.
The exporter still scans tasks for group states, context switches and wait
channels. The group thread count is also available in both modes.

All these metrics start with `namedprocess_namegroup_` and have at minimum
the labels `groupname` and `threadname`. Within each process group, threads
are grouped by `threadname`, the `comm` field (2) of `/proc/[pid]/task/[tid]/stat`.

### thread_count gauge

Number of threads in this thread subgroup.

### thread_cpu_seconds_total counter

Same as cpu_user_seconds_total and cpu_system_seconds_total, but broken down
per-thread subgroup.  Unlike cpu_user_seconds_total/cpu_system_seconds_total,
the label `cpumode` is used to distinguish between `user` and `system` time.

### thread_io_bytes_total counter

Same as read_bytes_total and write_bytes_total, but broken down
per-thread subgroup.  Unlike read_bytes_total/write_bytes_total,
the label `iomode` is used to distinguish between `read` and `write` bytes.

### thread_major_page_faults_total counter

Same as major_page_faults_total, but broken down per-thread subgroup.

### thread_minor_page_faults_total counter

Same as minor_page_faults_total, but broken down per-thread subgroup.

### thread_context_switches_total counter

Same as context_switches_total, but broken down per-thread subgroup.

## Process read errors

`namedprocess_scrape_procread_errors` counts failures to collect required
process metrics at startup and on each scrape. Unreadable `/proc/<pid>/stat`
and `status` files count even during matching. Process exits and intentionally
skipped reads do not count. Partial failures such as unreadable I/O counters
or a malformed task status are reported by `namedprocess_scrape_partial_errors`.

If a required read fails, the process is omitted from that scrape. When the
same PID and start time are observed again, the exporter uses the last
successful sample as the counter baseline. A failed sample while the process
was outside all groups makes the next successful sample a fresh baseline.
Decreases in CPU time or page faults reset only the affected counter.

## Instrumentation cost

process_exporter will consume CPU in proportion to the number of processes in
the system and the rate at which new ones are created.  The most expensive
parts - applying regexps and executing templates - are only applied once per
process seen, unless the command-line option -recheck is provided.

If you have mostly long-running processes process_exporter overhead should be
minimal: each time a scrape occurs, it will parse of /proc/$pid/stat and
/proc/$pid/cmdline for every process being monitored and add a few numbers.

## Dashboards

The [Named processes Grafana dashboard](https://grafana.com/grafana/dashboards/249-named-processes/)
shows how to visualize the exported metrics.

## Building

Build and run the tests on Linux with GNU Make and the Go toolchain listed in `go.mod`.
```
make
```

## Exposing metrics through HTTPS

web-config.yml
```
# Minimal TLS configuration example. Additionally, a certificate and a key file
# are needed.
tls_server_config:
  cert_file: server.crt
  key_file: server.key
```
Running
```
$ ./process_exporter -web.config.file web-config.yml &
$ curl -sk https://localhost:9256/metrics | grep process

# HELP namedprocess_scrape_errors general scrape errors: no proc metrics collected during a cycle
# TYPE namedprocess_scrape_errors counter
namedprocess_scrape_errors 0
# HELP namedprocess_scrape_partial_errors incremented each time a tracked proc's metrics collection fails partially, e.g. unreadable I/O stats
# TYPE namedprocess_scrape_partial_errors counter
namedprocess_scrape_partial_errors 0
# HELP namedprocess_scrape_procread_errors incremented each time a proc's metrics collection fails
# TYPE namedprocess_scrape_procread_errors counter
namedprocess_scrape_procread_errors 0
# HELP process_cpu_seconds_total Total user and system CPU time spent in seconds.
# TYPE process_cpu_seconds_total counter
process_cpu_seconds_total 0.21
# HELP process_exporter_build_info A metric with a constant '1' value labeled by version, revision, branch, and goversion from which process_exporter was built.
# TYPE process_exporter_build_info gauge
process_exporter_build_info{branch="",goversion="go1.17.3",revision="",version=""} 1
# HELP process_max_fds Maximum number of open file descriptors.
# TYPE process_max_fds gauge
process_max_fds 1.048576e+06
# HELP process_open_fds Number of open file descriptors.
# TYPE process_open_fds gauge
process_open_fds 10
```

For further information about TLS configuration, please visit: [exporter-toolkit](https://github.com/prometheus/exporter-toolkit/blob/master/docs/web-configuration.md)

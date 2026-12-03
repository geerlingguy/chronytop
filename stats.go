package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	history = 4000
	// authIndex is "Authenticated NTP packets" in the serverstats counters (chrony 4.0+).
	// It counts NTS requests, plus any from clients using symmetric keys.
	authIndex = 7
	// USER_HZ is 100 on all mainstream Linux architectures.
	clockTicks = 100
)

// Stats holds the latest samples and history.
type Stats struct {
	TrackingErr, SourcesErr, ServerErr error

	Iface     string
	Req, Drop []float64
	// Auth is authenticated (NTS or symmetric key) requests/s, aligned with Req.
	Auth         []float64
	Tracking     *Tracking
	Sources      []Source
	Server       []float64
	Clients      []Client // top offenders, sorted
	ClientsTotal int
	ClientsEvery time.Duration
	ClientsErr   error
	ClientsAt    time.Time
	Net          []float64
	NetRate      []float64
	UDPRate      []float64 // IPv4 and IPv6 datagrams in per second; -1 if unknown
	CPU          float64
	ChronydCPU   float64
	OwnCPU       float64
	MemTotal     float64
	MemUsed      float64
	ChronydRSS   float64

	chronydPID string
	prev       *snapshot
}

type snapshot struct {
	at                   time.Time
	server, net, udp     []float64
	cpuBusy, cpuTotal    float64
	chronydSecs, ownSecs float64
	chronydFound         bool
}

// Sample takes one sample of everything except the client list.
func (s *Stats) Sample(ctx context.Context, session *chronySession) {
	now := time.Now()
	s.sampleChrony(ctx, session)
	snap := &snapshot{at: now, server: s.Server}
	if !isRemote(session.network, session.address) {
		s.Net = netCounters(s.Iface)
		snap.net, snap.udp = s.Net, udpIn()
		snap.cpuBusy, snap.cpuTotal = cpuTicks()
		if s.chronydPID == "" {
			s.chronydPID = findPID("chronyd")
		}
		if secs, rss, ok := procUsage(s.chronydPID); ok {
			snap.chronydSecs, snap.chronydFound, s.ChronydRSS = secs, true, rss
		} else {
			s.chronydPID, s.ChronydRSS = "", 0
		}
		snap.ownSecs = ownCPUSeconds()
		s.MemTotal, s.MemUsed = memInfo()
	}

	if p := s.prev; p != nil {
		dt := now.Sub(p.at).Seconds()
		s.addServerRates(s.Server, p.server, dt)
		if len(s.Net) == 4 && len(p.net) == 4 {
			s.NetRate = make([]float64, 4)
			for i := range s.Net {
				s.NetRate[i] = (s.Net[i] - p.net[i]) / dt
			}
		}
		if len(snap.udp) == 2 && len(p.udp) == 2 {
			s.UDPRate = make([]float64, 2)
			for i := range snap.udp {
				s.UDPRate[i] = -1
				if snap.udp[i] >= 0 && p.udp[i] >= 0 {
					s.UDPRate[i] = (snap.udp[i] - p.udp[i]) / dt
				}
			}
		}
		if snap.cpuTotal > p.cpuTotal {
			s.CPU = (snap.cpuBusy - p.cpuBusy) / (snap.cpuTotal - p.cpuTotal) * 100
		}
		if snap.chronydFound && p.chronydFound {
			s.ChronydCPU = (snap.chronydSecs - p.chronydSecs) / dt * 100
		}
		s.OwnCPU = (snap.ownSecs - p.ownSecs) / dt * 100
	}
	s.prev = snap
}

// addServerRates appends request, drop and authenticated request rates from two serverstats samples.
func (s *Stats) addServerRates(cur, prev []float64, dt float64) {
	// Counters reset when chronyd restarts.
	if len(cur) < 2 || len(prev) < 2 || cur[0] < prev[0] || dt <= 0 {
		return
	}
	req := (cur[0] - prev[0]) / dt
	s.Req = appendCapped(s.Req, req)
	s.Drop = appendCapped(s.Drop, (cur[1]-prev[1])/dt)
	if len(cur) > authIndex && len(prev) > authIndex {
		s.Auth = appendCapped(s.Auth, min(req, max(0, cur[authIndex]-prev[authIndex])/dt))
	}
}

func appendCapped(v []float64, x float64) []float64 {
	v = append(v, x)
	if len(v) > history {
		v = v[len(v)-history:]
	}
	return v
}

func (s *Stats) sampleChrony(ctx context.Context, session *chronySession) {
	s.Tracking, s.Sources, s.Server = nil, nil, nil
	queried := false
	err := session.run(ctx, 2*time.Second, func(c *chronySocket) error {
		queried = true
		s.Tracking, s.TrackingErr = c.Tracking()
		s.Sources, s.SourcesErr = c.Sources()
		s.Server, s.ServerErr = c.ServerStats()
		return errors.Join(s.TrackingErr, s.SourcesErr, s.ServerErr)
	})
	if !queried {
		s.TrackingErr, s.SourcesErr, s.ServerErr = err, err, err
	}
}

func readFile(path string) string {
	b, err := os.ReadFile(path) // #nosec G304 -- only fixed /proc paths.
	if err != nil {
		return ""
	}
	return string(b)
}

func defaultIface() string {
	lines := strings.Split(readFile("/proc/net/route"), "\n")
	for _, line := range lines[min(1, len(lines)):] {
		if f := strings.Fields(line); len(f) > 1 && f[1] == "00000000" {
			return f[0]
		}
	}
	return "eth0"
}

// netCounters returns rx bytes, rx packets, tx bytes and tx packets.
func netCounters(iface string) []float64 {
	for _, line := range strings.Split(readFile("/proc/net/dev"), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if f := strings.Fields(rest); ok && strings.TrimSpace(name) == iface && len(f) >= 10 {
			return []float64{num(f[0]), num(f[1]), num(f[8]), num(f[9])}
		}
	}
	return nil
}

// udpIn returns UDP datagrams received over IPv4 and IPv6, all ports and
// interfaces, or -1 for a family whose counter isn't available.
func udpIn() []float64 {
	in := []float64{-1, -1}
	lines := strings.Split(readFile("/proc/net/snmp"), "\n")
	for i := 0; i+1 < len(lines); i++ {
		head, vals := strings.Fields(lines[i]), strings.Fields(lines[i+1])
		if len(head) > 1 && head[0] == "Udp:" && len(vals) == len(head) {
			if j := slices.Index(head, "InDatagrams"); j > 0 {
				in[0] = num(vals[j])
			}
			break
		}
	}
	for _, line := range strings.Split(readFile("/proc/net/snmp6"), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "Udp6InDatagrams" {
			in[1] = num(f[1])
		}
	}
	return in
}

// cpuTicks returns busy and total jiffies across all CPUs.
func cpuTicks() (busy, total float64) {
	line, _, _ := strings.Cut(readFile("/proc/stat"), "\n")
	f := strings.Fields(line)
	if len(f) < 9 {
		return 0, 0
	}
	for i, v := range f[1:9] {
		total += num(v)
		if i != 3 && i != 4 { // idle and iowait
			busy += num(v)
		}
	}
	return busy, total
}

func memInfo() (total, used float64) {
	var avail float64
	for _, line := range strings.Split(readFile("/proc/meminfo"), "\n") {
		k, v, _ := strings.Cut(line, ":")
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		switch k {
		case "MemTotal":
			total = num(f[0]) * 1024
		case "MemAvailable":
			avail = num(f[0]) * 1024
		}
	}
	return total, total - avail
}

func findPID(name string) string {
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err == nil &&
			strings.TrimSpace(readFile("/proc/"+e.Name()+"/comm")) == name {
			return e.Name()
		}
	}
	return ""
}

// procUsage returns CPU seconds and resident memory for a pid.
func procUsage(pid string) (secs, rss float64, ok bool) {
	if pid == "" {
		return 0, 0, false
	}
	stat := readFile("/proc/" + pid + "/stat")
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, 0, false
	}
	f := strings.Fields(stat[i+1:])
	if len(f) < 22 {
		return 0, 0, false
	}
	return (num(f[11]) + num(f[12])) / clockTicks, num(f[21]) * float64(os.Getpagesize()), true
}

func ownCPUSeconds() float64 {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil {
		return float64(ru.Utime.Nano()+ru.Stime.Nano()) / 1e9
	}
	return 0
}

func loadAvg() string {
	f := strings.Fields(readFile("/proc/loadavg"))
	if len(f) < 3 {
		return ""
	}
	return strings.Join(f[:3], " ")
}

func uptime() float64 {
	f := strings.Fields(readFile("/proc/uptime"))
	if len(f) == 0 {
		return 0
	}
	return num(f[0])
}

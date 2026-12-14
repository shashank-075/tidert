// Command load drives conversations against a runtime and reports the time of
// each turn. A turn is one user message answered by the agent: two model calls
// and one tool call in this benchmark.
//
//	load -target tide  -url http://127.0.0.1:8000 -key sk_... -agent bench-agent
//	load -target langgraph -url http://127.0.0.1:8200
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type result struct {
	Target      string  `json:"target"`
	Concurrency int     `json:"concurrency"`
	Turns       int     `json:"turns"`
	Errors      int     `json:"errors"`
	WallSec     float64 `json:"wall_s"`
	Throughput  float64 `json:"turns_per_s"`
	P50ms       float64 `json:"p50_ms"`
	P95ms       float64 `json:"p95_ms"`
	P99ms       float64 `json:"p99_ms"`
	MeanMs      float64 `json:"mean_ms"`
	RSSMB       float64 `json:"rss_mb,omitempty"`
	PeakRSSMB   float64 `json:"peak_rss_mb,omitempty"`
	CPUSec      float64 `json:"cpu_s,omitempty"`
	CPUMsTurn   float64 `json:"cpu_ms_per_turn,omitempty"`
	FirstError  string  `json:"first_error,omitempty"`
}

type driver interface {
	// open starts a conversation with its first message; turn sends the next.
	open() (conv string, err error)
	turn(conv string) error
}

func main() {
	target := flag.String("target", "tide", "tide or langgraph")
	url := flag.String("url", "http://127.0.0.1:8000", "runtime base URL")
	key := flag.String("key", "", "TideRT project secret key (sk_...)")
	agent := flag.String("agent", "bench-agent", "TideRT agent id")
	conc := flag.Int("c", 10, "concurrent conversations")
	turns := flag.Int("turns", 5, "turns per conversation")
	convs := flag.Int("convs", 0, "conversations in total (default: 10 x -c)")
	pids := flag.String("pids", "", "comma-separated server process ids to read memory from")
	jsonOut := flag.Bool("json", false, "print one JSON line instead of a table row")
	outFile := flag.String("out", "", "also append the result as one JSON line to this file")
	flag.Parse()

	if *convs == 0 {
		*convs = 10 * *conc
	}
	httpc := &http.Client{Timeout: 120 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: *conc * 2, MaxConnsPerHost: *conc * 2}}
	var d driver
	switch *target {
	case "tide":
		if *key == "" {
			fail("-key is required for tide")
		}
		d = &tide{c: httpc, base: strings.TrimRight(*url, "/"), key: *key, agent: *agent}
	case "langgraph":
		d = &langgraph{c: httpc, base: strings.TrimRight(*url, "/")}
	default:
		fail("unknown -target " + *target)
	}

	jobs := make(chan int)
	var mu sync.Mutex
	var lat []time.Duration
	errs := 0
	firstErr := ""
	record := func(dur time.Duration, err error) {
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs++
			if firstErr == "" {
				firstErr = err.Error()
			}
			return
		}
		lat = append(lat, dur)
	}

	peak := 0.0
	stop := make(chan struct{})
	if *pids != "" {
		go func() {
			t := time.NewTicker(100 * time.Millisecond)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-t.C:
					if v := rssMB(*pids); v > peak {
						peak = v
					}
				}
			}
		}()
	}

	cpu0 := 0.0
	if *pids != "" {
		cpu0 = cpuSec(*pids)
	}
	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < *conc; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range jobs {
				t0 := time.Now()
				conv, err := d.open()
				record(time.Since(t0), err)
				if err != nil {
					continue
				}
				for i := 1; i < *turns; i++ {
					t0 = time.Now()
					err := d.turn(conv)
					record(time.Since(t0), err)
				}
			}
		}()
	}
	for i := 0; i < *convs; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	wall := time.Since(start)
	close(stop)

	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	res := result{Target: *target, Concurrency: *conc, Turns: len(lat), Errors: errs, WallSec: wall.Seconds(), FirstError: firstErr}
	if len(lat) > 0 {
		var sum time.Duration
		for _, l := range lat {
			sum += l
		}
		res.Throughput = float64(len(lat)) / wall.Seconds()
		res.P50ms = ms(pct(lat, 50))
		res.P95ms = ms(pct(lat, 95))
		res.P99ms = ms(pct(lat, 99))
		res.MeanMs = ms(sum / time.Duration(len(lat)))
	}
	if *pids != "" {
		res.RSSMB = rssMB(*pids)
		res.PeakRSSMB = peak
		res.CPUSec = cpuSec(*pids) - cpu0
		if len(lat) > 0 {
			res.CPUMsTurn = res.CPUSec * 1000 / float64(len(lat))
		}
	}
	line, _ := json.Marshal(res)
	if *outFile != "" {
		if f, err := os.OpenFile(*outFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintln(f, string(line))
			f.Close()
		}
	}
	if *jsonOut {
		fmt.Println(string(line))
		return
	}
	fmt.Printf("%-10s c=%-5d turns=%-6d err=%-4d %8.1f turns/s  p50 %7.2f ms  p95 %7.2f ms  p99 %7.2f ms  peak RSS %6.0f MB  CPU %6.2f ms/turn\n",
		res.Target, res.Concurrency, res.Turns, res.Errors, res.Throughput, res.P50ms, res.P95ms, res.P99ms, res.PeakRSSMB, res.CPUMsTurn)
	if firstErr != "" {
		fmt.Println("  first error:", firstErr)
	}
}

type tide struct {
	c     *http.Client
	base  string
	key   string
	agent string
	n     sync.Mutex
	seq   int
}

func (d *tide) user() string {
	d.n.Lock()
	defer d.n.Unlock()
	d.seq++
	return "bench-user-" + strconv.Itoa(d.seq%1000)
}

func (d *tide) post(path, user string, body any) (map[string]any, error) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, d.base+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+d.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Runtime-User", user)
	return doJSON(d.c, req)
}

// Conversations are tracked with their user, so each turn is sent for the
// user who owns the conversation.
var owners sync.Map

func (d *tide) open() (string, error) {
	u := d.user()
	out, err := d.post("/v1/conversations", u, map[string]any{"agent": d.agent, "message": "Is rice in stock?", "wait": 60})
	if err != nil {
		return "", err
	}
	if err := completed(out); err != nil {
		return "", err
	}
	id, _ := out["id"].(string)
	if id == "" {
		return "", fmt.Errorf("no conversation id")
	}
	owners.Store(id, u)
	return id, nil
}

func (d *tide) turn(conv string) error {
	u, _ := owners.Load(conv)
	user, _ := u.(string)
	out, err := d.post("/v1/conversations/"+conv+"/messages", user, map[string]any{"content": "And now?", "wait": 60})
	if err != nil {
		return err
	}
	return completed(out)
}

func completed(out map[string]any) error {
	if st, _ := out["status"].(string); st != "completed" {
		b, _ := json.Marshal(out)
		if len(b) > 300 {
			b = b[:300]
		}
		return fmt.Errorf("status %q: %s", st, b)
	}
	if reply, _ := out["reply"].(string); strings.TrimSpace(reply) == "" {
		return fmt.Errorf("empty reply")
	}
	return nil
}

type langgraph struct {
	c    *http.Client
	base string
	n    sync.Mutex
	seq  int
}

func (l *langgraph) send(thread string) error {
	b, _ := json.Marshal(map[string]any{"message": "Is rice in stock?"})
	req, _ := http.NewRequest(http.MethodPost, l.base+"/threads/"+thread+"/turn", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	out, err := doJSON(l.c, req)
	if err != nil {
		return err
	}
	if reply, _ := out["reply"].(string); strings.TrimSpace(reply) == "" {
		return fmt.Errorf("empty reply")
	}
	return nil
}

func (l *langgraph) open() (string, error) {
	l.n.Lock()
	l.seq++
	id := fmt.Sprintf("t-%d-%d", time.Now().UnixNano(), l.seq)
	l.n.Unlock()
	return id, l.send(id)
}

func (l *langgraph) turn(conv string) error { return l.send(conv) }

func doJSON(c *http.Client, req *http.Request) (map[string]any, error) {
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		if len(body) > 300 {
			body = body[:300]
		}
		return nil, fmt.Errorf("%s: %s", resp.Status, body)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return out, nil
}

func pct(sorted []time.Duration, p int) time.Duration {
	i := (len(sorted)*p + 99) / 100
	if i < 1 {
		i = 1
	}
	if i > len(sorted) {
		i = len(sorted)
	}
	return sorted[i-1]
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// tree lists the given processes and all their descendants, read from
// /proc (Linux): the children of every thread, since a Go program starts its
// workers from any of them.
func tree(pids string) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(pid string)
	walk = func(pid string) {
		if seen[pid] {
			return
		}
		seen[pid] = true
		out = append(out, pid)
		tasks, _ := os.ReadDir("/proc/" + pid + "/task")
		for _, task := range tasks {
			if b, err := os.ReadFile("/proc/" + pid + "/task/" + task.Name() + "/children"); err == nil {
				for _, c := range strings.Fields(string(b)) {
					walk(c)
				}
			}
		}
	}
	for _, p := range strings.Split(pids, ",") {
		if p = strings.TrimSpace(p); p != "" {
			walk(p)
		}
	}
	return out
}

// rssMB sums the resident memory of the given processes and their
// descendants.
func rssMB(pids string) float64 {
	total := 0.0
	for _, pid := range tree(pids) {
		b, err := os.ReadFile("/proc/" + pid + "/status")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "VmRSS:") {
				if f := strings.Fields(line); len(f) >= 2 {
					kb, _ := strconv.ParseFloat(f[1], 64)
					total += kb / 1024
				}
			}
		}
	}
	return total
}

// cpuSec is the CPU time, user and system, that the given processes and
// their descendants have used, those that ended included.
func cpuSec(pids string) float64 {
	const ticks = 100.0
	total := 0.0
	for _, pid := range tree(pids) {
		b, err := os.ReadFile("/proc/" + pid + "/stat")
		if err != nil {
			continue
		}
		s := string(b)
		f := strings.Fields(s[strings.LastIndexByte(s, ')')+2:])
		for _, i := range []int{11, 12, 13, 14} {
			if i < len(f) {
				v, _ := strconv.ParseFloat(f[i], 64)
				total += v / ticks
			}
		}
	}
	return total
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "load:", msg)
	os.Exit(2)
}

package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Many uploads from both kinds of job: never two at once.
func TestASRQueueOneAtATime(t *testing.T) {
	q := newASRQueue()
	var now, peak atomic.Int32
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := q.acquire(context.Background(), asrPrio(i%2))
			if err != nil {
				t.Error(err)
				return
			}
			n := now.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			now.Add(-1)
			release()
			release() // a second release is harmless
		}()
	}
	wg.Wait()
	if peak.Load() != 1 {
		t.Fatalf("%d uploads at once, want 1", peak.Load())
	}
}

// waitQueued waits until n uploads wait at priority p.
func waitQueued(t *testing.T, q *asrQueue, p asrPrio, n int) {
	t.Helper()
	waitFor(t, "queued uploads", func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.waiting[p]) == n
	})
}

// The wait hook says what holds the slot and how many go first, and is not
// called when the slot is free.
func TestASRQueueNotesWait(t *testing.T) {
	q := newASRQueue()
	called := false
	free, err := q.acquireNoting(context.Background(), prioSync, func(asrPrio, int) { called = true })
	if err != nil || called {
		t.Fatalf("free slot: err %v, hook called %v", err, called)
	}
	free()
	hold, _ := q.acquire(context.Background(), prioMake)
	type note struct {
		holder asrPrio
		ahead  int
	}
	notes := make(chan note, 2)
	done := make(chan struct{})
	for i := 0; i < 2; i++ {
		go func() {
			release, err := q.acquireNoting(context.Background(), prioSync, func(h asrPrio, a int) { notes <- note{h, a} })
			if err == nil {
				release()
			}
			done <- struct{}{}
		}()
		waitQueued(t, q, prioSync, i+1)
	}
	a, b := <-notes, <-notes
	if a.ahead > b.ahead {
		a, b = b, a // the hooks run outside the lock, in either order
	}
	if a != (note{prioMake, 1}) || b != (note{prioMake, 2}) {
		t.Errorf("waiters noted %+v and %+v, want a make holding with 1 and 2 first", a, b)
	}
	if prioMake.String() != "a subtitle being written" || prioSync.String() != "another sync" {
		t.Error("holder names")
	}
	hold()
	<-done
	<-done
}

// A waiting make goes before syncs that waited longer; each kind keeps its
// own order.
func TestASRQueueMakesFirst(t *testing.T) {
	q := newASRQueue()
	hold, err := q.acquire(context.Background(), prioSync)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	start := func(name string, p asrPrio, queued int) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := q.acquire(context.Background(), p)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			release()
		}()
		waitQueued(t, q, p, queued)
	}
	start("sync1", prioSync, 1)
	start("sync2", prioSync, 2)
	start("make1", prioMake, 1)
	start("make2", prioMake, 2)
	hold()
	wg.Wait()
	want := []string{"make1", "make2", "sync1", "sync2"}
	for i := range want {
		if i >= len(order) || order[i] != want[i] {
			t.Fatalf("order %v, want %v", order, want)
		}
	}
	if q.busy {
		t.Error("slot still taken after every release")
	}
}

// A stop while waiting leaves the queue; the slot still passes on.
func TestASRQueueCancelWhileWaiting(t *testing.T) {
	q := newASRQueue()
	hold, _ := q.acquire(context.Background(), prioMake)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		_, err := q.acquire(ctx, prioMake)
		done <- err
	}()
	waitQueued(t, q, prioMake, 1)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	waitQueued(t, q, prioMake, 0)
	hold()
	release, err := q.acquire(context.Background(), prioSync)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

// The pause after a timeout holds back both kinds of upload.
func TestASRQueuePauseAppliesToBoth(t *testing.T) {
	q := newASRQueueWith(120*time.Millisecond, time.Second)
	q.timedOut()
	for _, p := range []asrPrio{prioMake, prioSync} {
		t0 := time.Now()
		release, err := q.acquire(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		release()
		if d := time.Since(t0); p == prioMake && d < 80*time.Millisecond {
			t.Errorf("make upload after %s, inside the pause", d)
		}
	}
	q.timedOut() // 240 ms now
	t0 := time.Now()
	release, err := q.acquire(context.Background(), prioSync)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if d := time.Since(t0); d < 150*time.Millisecond {
		t.Errorf("sync upload after %s, inside the doubled pause", d)
	}
}

// downServer is a Whisper server that can't be reached until up is set.
type downServer struct {
	up              atomic.Bool
	probes, inProbe atomic.Int32
	maxIn           atomic.Int32
}

func (d *downServer) probe(ctx context.Context) error {
	n := d.inProbe.Add(1)
	defer d.inProbe.Add(-1)
	if n > d.maxIn.Load() {
		d.maxIn.Store(n)
	}
	d.probes.Add(1)
	time.Sleep(2 * time.Millisecond)
	if d.up.Load() {
		return nil
	}
	return fmt.Errorf("%w: refused", ErrASR)
}

func downQueue(d *downServer, log *syncBuf) *asrQueue {
	q := newASRQueue()
	q.watchDown(d.probe, func(f string, a ...any) { fmt.Fprintf(log, f+"\n", a...) })
	q.probeEvery = 20 * time.Millisecond
	return q
}

// While the server can't be reached no upload is sent; one waiter tries
// GET /asr at a time, the going and the coming back are logged once each,
// and every upload goes out once it answers.
func TestASRQueueWaitsWhileDown(t *testing.T) {
	if asrProbeEvery != 30*time.Second {
		t.Fatal("GET /asr is tried every 30 s")
	}
	d, log := &downServer{}, &syncBuf{}
	q := downQueue(d, log)
	var sends atomic.Int32
	var sentWhileDown atomic.Bool
	do := func() error {
		sends.Add(1)
		if !d.up.Load() {
			return fmt.Errorf("%w (dial tcp: connection refused)", errASRDown)
		}
		return nil
	}
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for i, p := range []asrPrio{prioMake, prioSync, prioSync} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- q.send(context.Background(), p, nil, nil, do)
		}()
		if i == 0 {
			waitFor(t, "the server to be marked down", func() bool { q.mu.Lock(); defer q.mu.Unlock(); return q.down })
		}
	}
	time.Sleep(150 * time.Millisecond)
	if n := sends.Load(); n != 1 {
		sentWhileDown.Store(true)
		t.Errorf("%d uploads while the server was down, want only the first", n)
	}
	d.up.Store(true)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if sends.Load() != 4 {
		t.Errorf("%d uploads, want the failed one again and the two waiting", sends.Load())
	}
	if d.probes.Load() < 3 || d.maxIn.Load() != 1 {
		t.Errorf("%d probes, %d at once; want several, one at a time", d.probes.Load(), d.maxIn.Load())
	}
	l := log.String()
	if strings.Count(l, "Whisper server went away") != 1 || strings.Count(l, "Whisper server is back after") != 1 ||
		!strings.Contains(l, "trying GET /asr every 20ms") {
		t.Errorf("log:\n%s", l)
	}
	// A timeout is not "down": returned at once, nothing waits.
	err := q.send(context.Background(), prioSync, nil, nil, func() error { return errASRTimeout })
	if !errors.Is(err, errASRTimeout) || q.down {
		t.Errorf("timeout: %v, down %v", err, q.down)
	}
}

// A waiter gives up at its giveUp time or when stopped; without watchDown
// errASRDown is returned as it is.
func TestASRQueueDownGiveUp(t *testing.T) {
	d, log := &downServer{}, &syncBuf{}
	q := downQueue(d, log)
	down := func() error { return errASRDown }
	start := time.Now()
	err := q.send(context.Background(), prioMake, nil, func() time.Time { return start.Add(100 * time.Millisecond) }, down)
	if !errors.Is(err, errASRDown) || !strings.Contains(err.Error(), "HolyArrs no longer waits") || time.Since(start) < 100*time.Millisecond {
		t.Errorf("give up: %v after %s", err, time.Since(start))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := q.send(ctx, prioSync, nil, nil, down); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("stopped while down: %v", err)
	}
	if q.probing {
		t.Error("a prober that left is still marked")
	}
	plain := newASRQueue()
	calls := 0
	if err := plain.send(context.Background(), prioSync, nil, nil, func() error { calls++; return errASRDown }); !errors.Is(err, errASRDown) || calls != 1 {
		t.Errorf("without watchDown: %v after %d", err, calls)
	}
}

// A 502, 503 or 504 while GET /asr answers is a busy server: a timeout at
// once, for the backoff, with nothing marked away. When GET /asr fails too,
// it is away and uploads wait.
func TestASRQueueGatewayBusyOrAway(t *testing.T) {
	gw := fmt.Errorf("%w 504 for http://whisper.test:9000: Gateway Timeout", errASRGateway)
	d, log := &downServer{}, &syncBuf{}
	d.up.Store(true)
	q := downQueue(d, log)
	calls := 0
	err := q.send(context.Background(), prioMake, nil, nil, func() error { calls++; return gw })
	if !errors.Is(err, errASRTimeout) || errors.Is(err, errASRDown) || calls != 1 || q.down || d.probes.Load() != 1 {
		t.Errorf("busy: %v after %d sends and %d probes, down %v", err, calls, d.probes.Load(), q.down)
	}
	if !strings.Contains(err.Error(), "GET /asr answers: the server is busy") || strings.Contains(log.String(), "went away") {
		t.Errorf("busy: %v; log %s", err, log)
	}
	d.up.Store(false)
	calls = 0
	go func() { time.Sleep(100 * time.Millisecond); d.up.Store(true) }()
	err = q.send(context.Background(), prioMake, nil, nil, func() error {
		calls++
		if calls == 1 {
			return gw
		}
		return nil
	})
	if err != nil || calls != 2 || strings.Count(log.String(), "went away") != 1 || strings.Count(log.String(), "is back after") != 1 {
		t.Errorf("away: %v after %d sends; log %s", err, calls, log)
	}
}

// After a lost connection or a 403, GET /asr decides: answered, the error
// is returned as it is; failing too, the server is away and the upload waits
// and goes out again.
func TestASRQueueLostOrForbidden(t *testing.T) {
	for _, e := range []error{
		fmt.Errorf("%w: upload to http://whisper.test:9000 failed: read: connection reset by peer", errASRLost),
		fmt.Errorf("%w from http://whisper.test:9000: %q", errASRForbidden, ""),
	} {
		d, log := &downServer{}, &syncBuf{}
		d.up.Store(true)
		q := downQueue(d, log)
		calls := 0
		err := q.send(context.Background(), prioSync, nil, nil, func() error { calls++; return e })
		if err != e || calls != 1 || d.probes.Load() != 1 || q.down || log.String() != "" {
			t.Errorf("%v with GET /asr up: %v after %d sends, %d probes; log %s", e, err, calls, d.probes.Load(), log)
		}
		d.up.Store(false)
		calls = 0
		go func() { time.Sleep(100 * time.Millisecond); d.up.Store(true) }()
		err = q.send(context.Background(), prioSync, nil, nil, func() error {
			if calls++; calls == 1 {
				return e
			}
			return nil
		})
		l := log.String()
		if err != nil || calls != 2 || strings.Count(l, "went away") != 1 || strings.Count(l, "is back after") != 1 {
			t.Errorf("%v with GET /asr down: %v after %d sends; log %s", e, err, calls, l)
		}
		if hint := strings.Contains(l, "is not one of your own hosts"); hint != errors.Is(e, errASRForbidden) {
			t.Errorf("%v: proxy hint %v; log %s", e, hint, l)
		}
	}
}

// End to end through HolyArrs's proxy: Whisper stops mid-run, the upload
// gets the proxy's empty 403 (or a reset), GET /asr gets it too, and the
// upload waits and goes out when Whisper is back.
func TestASRQueueThroughStoppedProxy(t *testing.T) {
	var stopped atomic.Bool
	stopped.Store(true)
	w := viaProxy(t, holyArrsProxy(t, &fakeWhisper{t: t}, &stopped))
	log := &syncBuf{}
	q := newASRQueue()
	q.watchDown(w.Ready, func(f string, a ...any) { fmt.Fprintf(log, f+"\n", a...) })
	q.probeEvery = 20 * time.Millisecond
	go func() { time.Sleep(150 * time.Millisecond); stopped.Store(false) }()
	path := windowFile(t, bytes.Repeat([]byte("mka!"), 50_000))
	var tr Transcript
	err := q.send(context.Background(), prioSync, nil, nil, func() error {
		var err error
		tr, err = w.Transcribe(context.Background(), path, "")
		return err
	})
	if err != nil || len(tr.Segments) == 0 {
		t.Fatalf("%v, %d segments", err, len(tr.Segments))
	}
	if l := log.String(); strings.Count(l, "went away") != 1 || strings.Count(l, "is back after") != 1 {
		t.Errorf("log: %s", l)
	}
}

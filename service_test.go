package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func measurement(i, v int) sample {
	cpu, rps := 45.0, uint32(v)
	return sample{time.Unix(int64(i), 0).UTC(), &cpu, &rps}
}

func TestWindow(t *testing.T) {
	var window []float64
	for i := 0; i < 50; i++ {
		if r := analyze(measurement(i, 100), window); r.Forecast != nil || r.Anomaly != nil {
			t.Fatal("prediction during warm-up")
		}
		window = append(window, float64(90+20*(i%2)))
	}
	for _, tc := range []struct {
		value   int
		anomaly bool
	}{{100, false}, {120, false}, {121, true}, {79, true}} {
		r := analyze(measurement(51, tc.value), window)
		if *r.Forecast != 100 || *r.Anomaly != tc.anomaly {
			t.Fatalf("value %d: %+v", tc.value, r)
		}
	}
	for i := range window {
		window[i] = 100
	}
	for _, v := range []int{100, 101} {
		r := analyze(measurement(55, v), window)
		if *r.Anomaly != (v != 100) {
			t.Fatal("constant window")
		}
	}
}

func TestSyntheticStream(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	var previous []float64
	var total, correct, normal, falseAlarms, spikes, detected int
	for i := 0; i < 2000; i++ {
		spike := i%97 == 70
		v := 300 + rng.Intn(31) - 15
		if spike {
			v += 150
		}
		r := analyze(measurement(i, v), previous)
		if r.Anomaly != nil {
			total++
			if *r.Forecast >= .9*float64(v) && *r.Forecast <= 1.1*float64(v) {
				correct++
			}
			if spike {
				spikes++
				if *r.Anomaly {
					detected++
				}
			} else {
				normal++
				if *r.Anomaly {
					falseAlarms++
				}
			}
		}
		previous = append(previous, float64(v))
		if len(previous) > windowSize {
			previous = previous[1:]
		}
	}
	t.Logf("within 10%%: %d/%d; false positives: %d/%d; spikes detected: %d/%d", correct, total, falseAlarms, normal, detected, spikes)
	if correct*100 <= 70*total || falseAlarms*100 >= 10*normal || detected != spikes {
		t.Fatal("synthetic quality check failed")
	}
}

func TestInvalidRequests(t *testing.T) {
	handler := analyzeHandler(nil)
	for _, body := range []string{"{}", `{"timestamp":"2026-01-01T00:00:00Z","cpu":101,"rps":1}`, `{"timestamp":"2026-01-01T00:00:00Z","cpu":0,"rps":-1}`, `{"timestamp":"2026-01-01T00:00:00Z","cpu":0,"rps":0} {}`} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest(http.MethodPost, "/analyze", strings.NewReader(body)))
		if w.Code != 400 {
			t.Fatalf("%s: %d", body, w.Code)
		}
	}
}

func TestRedisHTTP(t *testing.T) {
	bin, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("redis-server executable required")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	cmd := exec.Command(bin, "--bind", "127.0.0.1", "--port", strconv.Itoa(port), "--save", "", "--appendonly", "no", "--dir", filepath.Clean(t.TempDir()))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	queue := make(chan job)
	defer close(queue)
	for i := 0; i < 2; i++ {
		go work(queue, &redisStore{address: address})
	}
	handler := analyzeHandler(queue)
	post := func(i, v int) string {
		b, _ := json.Marshal(measurement(i, v))
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequest("POST", "/analyze", strings.NewReader(string(b))))
		if w.Code != 200 {
			t.Fatalf("request %d: %s", i, w.Body.String())
		}
		return w.Body.String()
	}
	for i := 0; i < 50; i++ {
		post(i, 100)
	}
	first := post(50, 150)
	if post(50, 150) != first {
		t.Fatal("replayed response differs")
	}
	var r result
	if err := json.Unmarshal([]byte(first), &r); err != nil || r.Anomaly == nil || !*r.Anomaly || *r.Forecast != 100 {
		t.Fatal(first)
	}
	if err := json.Unmarshal([]byte(post(51, 100)), &r); err != nil || *r.Forecast != 101 {
		t.Fatal("duplicate advanced the window")
	}
}

func TestHTTPStorageFailure(t *testing.T) {
	queue := make(chan job)
	go func() { j := <-queue; j.done <- reply{err: fmt.Errorf("offline")} }()
	w := httptest.NewRecorder()
	b, _ := json.Marshal(measurement(1, 0))
	analyzeHandler(queue)(w, httptest.NewRequestWithContext(context.Background(), "POST", "/analyze", strings.NewReader(string(b))))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
}

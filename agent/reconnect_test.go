package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRelayBackoffProgressionAndJitter(t *testing.T) {
	now := time.Now()
	err := errors.New("offline")
	for _, sample := range []float64{0, 0.5, 1} {
		var b relayBackoff
		for _, seconds := range []time.Duration{3, 6, 12, 24, 48, 60, 60} {
			base := seconds * time.Second
			delay, _ := b.recordFailure("relay disconnected", err, now, sample)
			want := base
			switch sample {
			case 0:
				want = base * 4 / 5
			case 1:
				want = min(time.Minute, base*6/5)
			}
			if delay != want {
				t.Fatalf("base %s sample %g: delay %s, want %s", base, sample, delay, want)
			}
		}
	}
}

func TestRelayBackoffTLS(t *testing.T) {
	cert := &x509.Certificate{}
	for _, err := range []error{
		x509.UnknownAuthorityError{Cert: cert},
		&x509.UnknownAuthorityError{Cert: cert},
		x509.CertificateInvalidError{Cert: cert},
		x509.HostnameError{Certificate: cert},
		tls.RecordHeaderError{Msg: "invalid record"},
	} {
		var b relayBackoff
		wrapped := fmt.Errorf("handshake: %w", err)
		first, _ := b.recordFailure("enroll agent", wrapped, time.Now(), 0)
		next, _ := b.recordFailure("relay disconnected", wrapped, time.Now(), 0.5)
		if first != 30*time.Second || next != time.Minute {
			t.Errorf("%T: delays %s, %s", err, first, next)
		}
	}
}

func TestRelayBackoffLogsAndRecovery(t *testing.T) {
	var b relayBackoff
	now := time.Now()
	fail := func(after time.Duration, message string) (time.Duration, string) {
		return b.recordFailure("relay disconnected", errors.New(message), now.Add(after), 0.5)
	}
	if b.recovered() != "" {
		t.Fatal("unexpected recovery on first connection")
	}
	if _, line := fail(0, "offline"); !strings.Contains(line, "offline") || !strings.Contains(line, "3s") {
		t.Fatalf("first log: %q", line)
	}
	if _, line := fail(59*time.Second, "offline"); line != "" {
		t.Fatalf("duplicate log: %q", line)
	}
	if _, line := fail(time.Minute, "offline"); !strings.Contains(line, "attempt 3") {
		t.Fatalf("reminder: %q", line)
	}
	if _, line := fail(61*time.Second, "timeout"); !strings.Contains(line, "timeout") {
		t.Fatalf("changed error: %q", line)
	}
	if line := b.recovered(); !strings.Contains(line, "reconnected") || !strings.Contains(line, "4") || b.recovered() != "" {
		t.Fatalf("expected one recovery log, got %q", line)
	}
	b.sessionEnded(30*time.Second - time.Nanosecond)
	if delay, line := fail(62*time.Second, "timeout"); delay != 48*time.Second || line == "" {
		t.Fatalf("short session: delay %s, log %q", delay, line)
	}
	b.recovered()
	b.sessionEnded(30 * time.Second)
	if delay, line := fail(93*time.Second, "timeout"); delay != 3*time.Second || line == "" {
		t.Fatalf("healthy session: delay %s, log %q", delay, line)
	}
}

func TestRelayBackoffEnrollmentErrors(t *testing.T) {
	if !retryableEnrollmentError(&net.DNSError{Err: "unavailable"}) ||
		!retryableEnrollmentError(&httpStatusError{status: http.StatusTooManyRequests}) ||
		retryableEnrollmentError(&httpStatusError{status: http.StatusUnauthorized}) {
		t.Fatal("unexpected enrollment retry policy")
	}
}

func TestRelayBackoffEnrollmentCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	a, err := New(Config{ServerURL: srv.URL, DataDir: t.TempDir(), Cwd: t.TempDir(), AppServerURL: "ws://localhost:1"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	for a.ConnectionSnapshot().State != Retrying {
		select {
		case err := <-done:
			t.Fatalf("Run exited before retry: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
		if time.Since(start) > 2*time.Second {
			t.Fatal("no retry scheduled")
		}
	}
	retryAt := a.ConnectionSnapshot().NextRetryAt
	if retryAt == nil || retryAt.Sub(start) < 2400*time.Millisecond || time.Until(*retryAt) > 3600*time.Millisecond {
		t.Fatalf("unexpected first retry time: %v", retryAt)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt enrollment backoff")
	}
}

func TestWriteRelayFrameClosedConnection(t *testing.T) {
	if !isClosedRelayWrite(fmt.Errorf("write: %w", net.ErrClosed)) ||
		!isClosedRelayWrite(errors.New("write tcp: use of closed network connection")) ||
		isClosedRelayWrite(io.ErrUnexpectedEOF) {
		t.Fatal("incorrect closed connection classification")
	}
	_, conn := testWebsocketPair(t)
	_ = conn.Close()
	var logs bytes.Buffer
	original := log.Writer()
	log.SetOutput(&logs)
	err := (&Agent{}).writeRelayFrame(conn, []byte("test"))
	log.SetOutput(original)
	if err == nil || !isClosedRelayWrite(err) || strings.Contains(logs.String(), "relay write:") {
		t.Fatalf("expected a silent closed connection error, got %v", err)
	}
}

func TestListDevicesReusesHTTPClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[]}`)
	}))
	defer srv.Close()
	a := newLANTestAgent(t, srv.URL)
	var reused []bool
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { reused = append(reused, info.Reused) },
	})
	if _, err := a.ListDevices(ctx); err != nil {
		t.Fatal(err)
	}
	client := a.httpClient
	if client == nil || client.Timeout != 15*time.Second {
		t.Fatal("missing client or incorrect timeout")
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport.MaxIdleConnsPerHost != 4 || transport.DisableKeepAlives {
		t.Fatal("unexpected HTTP transport")
	}
	if _, err := a.ListDevices(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.requestMethod(ctx, http.MethodPost, "/test", nil, nil); err != nil {
		t.Fatal(err)
	}
	if a.httpClient != client || !slices.Equal(reused, []bool{false, true, true}) {
		t.Fatalf("expected shared client and connection, reuse: %v", reused)
	}
}

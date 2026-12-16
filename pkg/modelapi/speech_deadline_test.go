package modelapi

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSpeechSlowClientCannotOutliveRequestDeadline(t *testing.T) {
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(testSpeechWAVHeader(0))
		chunk := strings.Repeat("x", 32*1024)
		for {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
			if err := http.NewResponseController(w).Flush(); err != nil {
				return
			}
		}
	}))
	defer engine.Close()
	model, _ := testCatalog(t, engine.URL).Model("qwen3-tts")
	done := make(chan Result, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 150*time.Millisecond)
		defer cancel()
		result, err := (Proxy{}).Speech(ctx, w, model, SpeechRequest{Input: "hello"})
		if err == nil {
			t.Error("stalled delivery reported success")
		}
		done <- result
	}))
	defer proxy.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(proxy.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetReadBuffer(1024)
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, err = fmt.Fprint(conn, "GET / HTTP/1.1\r\nHost: test\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 {
		t.Fatal(response.StatusCode)
	}
	select {
	case result := <-done:
		if result.Bytes <= 44 {
			t.Fatal("slow writer path did not deliver audio before cancellation")
		}
		if result.Delivered {
			t.Fatal("undelivered body was chargeable")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("slow socket kept delivery alive")
	}
}

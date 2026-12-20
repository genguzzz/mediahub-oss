package agentd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestQueryAndSteer(t *testing.T) {
	var steered string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/v1/turns/T1/input" {
			b, _ := io.ReadAll(r.Body)
			steered = string(b)
			w.Write([]byte("{}"))
			return
		}
		f := w.(http.Flusher)
		for _, l := range []string{`{"type":"agentd_turn","id":"T1"}`, `{"type":"system","subtype":"init"}`, `{"type":"system","subtype":"status","status":"compacting"}`, `{"type":"result","subtype":"success"}`, `{"type":"agentd_end"}`} {
			fmt.Fprintln(w, l)
			f.Flush()
		}
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL, Token: "tok"}
	s, err := c.Query(context.Background(), Request{Prompt: "hi", Steerable: true})
	if err != nil || s.TurnID != "T1" {
		t.Fatalf("query %v %+v", err, s)
	}
	if ok, err := c.Steer(context.Background(), s.TurnID, "more"); !ok || err != nil || steered != `{"text":"more"}` {
		t.Fatalf("steer %v %v %q", ok, err, steered)
	}
	var types []string
	for {
		m, err := s.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, m.Type+"/"+m.Subtype)
	}
	if fmt.Sprint(types) != "[system/init system/status result/success]" {
		t.Fatal(types)
	}
	bad := &Client{URL: srv.URL, Token: "x"}
	if _, err := bad.Query(context.Background(), Request{Prompt: "hi"}); err == nil {
		t.Fatal("unauthorized accepted")
	}
}

func TestErrorLine(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"type":"agentd_turn","id":"T"}`)
		fmt.Fprintln(w, `{"type":"agentd_error","status":429,"error":"所有 AI 通道都在忙"}`)
	}))
	defer srv.Close()
	s, err := (&Client{URL: srv.URL, Token: "t"}).Query(context.Background(), Request{Prompt: "x"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Next()
	var ae *Error
	if !errors.As(err, &ae) || ae.Status != 429 || ae.Message != "所有 AI 通道都在忙" {
		t.Fatalf("%v", err)
	}
}

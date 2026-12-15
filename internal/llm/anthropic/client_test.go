package anthropic_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neuro-bot/neuro-bot/internal/llm"
	"github.com/neuro-bot/neuro-bot/internal/llm/anthropic"
)

const okBody = `{"content":[{"type":"text","text":"hola"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2}}`

func TestComplete_SendsHeadersAndTools(t *testing.T) {
	var gotReq map[string]any
	var hdr http.Header
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr = r.Header.Clone()
		path = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotReq)
		_, _ = w.Write([]byte(okBody))
	}))
	defer srv.Close()

	c := anthropic.New("test-key", anthropic.WithBaseURL(srv.URL))
	img := []byte{1, 2, 3}
	_, err := c.Complete(context.Background(), llm.Request{
		Model: "m", System: "sys", MaxTokens: 100,
		Messages: []llm.Message{{Role: "user", Text: "foto", Images: []llm.Image{{MediaType: "image/png", Data: img}}}},
		Tools:    []llm.Tool{{Name: "t", Description: "d", Schema: json.RawMessage(`{"type":"object"}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/messages" || hdr.Get("x-api-key") != "test-key" ||
		hdr.Get("anthropic-version") != "2023-06-01" || !strings.HasPrefix(hdr.Get("content-type"), "application/json") {
		t.Fatalf("headers/path: %s %v", path, hdr)
	}
	if gotReq["model"] != "m" || gotReq["system"] != "sys" || gotReq["max_tokens"].(float64) != 100 {
		t.Fatalf("req: %v", gotReq)
	}
	tool := gotReq["tools"].([]any)[0].(map[string]any)
	if tool["name"] != "t" || tool["description"] != "d" || tool["input_schema"].(map[string]any)["type"] != "object" {
		t.Fatalf("tool: %v", tool)
	}
	content := gotReq["messages"].([]any)[0].(map[string]any)["content"].([]any)
	var found bool
	for _, b := range content {
		m := b.(map[string]any)
		if m["type"] == "image" {
			s := m["source"].(map[string]any)
			found = s["type"] == "base64" && s["media_type"] == "image/png" && s["data"] == base64.StdEncoding.EncodeToString(img)
		}
	}
	if !found {
		t.Fatalf("image block missing: %v", content)
	}
}

func TestComplete_ParsesTextAndToolUse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"voy"},{"type":"tool_use","id":"tu_1","name":"buscar","input":{"a":1}}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}}`))
	}))
	defer srv.Close()
	r, err := anthropic.New("k", anthropic.WithBaseURL(srv.URL)).Complete(context.Background(), llm.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Text != "voy" || r.StopReason != "tool_use" || r.Usage.InputTokens != 10 || r.Usage.OutputTokens != 5 {
		t.Fatalf("resp: %+v", r)
	}
	if len(r.ToolCalls) != 1 || r.ToolCalls[0].ID != "tu_1" || r.ToolCalls[0].Name != "buscar" || string(r.ToolCalls[0].Args) != `{"a":1}` {
		t.Fatalf("calls: %+v", r.ToolCalls)
	}
}

func TestComplete_ToolResultRoundTrip(t *testing.T) {
	var gotReq map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotReq)
		_, _ = w.Write([]byte(okBody))
	}))
	defer srv.Close()
	_, err := anthropic.New("k", anthropic.WithBaseURL(srv.URL)).Complete(context.Background(), llm.Request{
		Model: "m",
		Messages: []llm.Message{
			{Role: "user", Text: "hola"},
			{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "tu_1", Name: "buscar", Args: json.RawMessage(`{"a":1}`)}}},
			{Role: "user", ToolResults: []llm.ToolResult{{CallID: "tu_1", Content: "fallo", IsError: true}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs := gotReq["messages"].([]any)
	tu := msgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if tu["type"] != "tool_use" || tu["id"] != "tu_1" || tu["name"] != "buscar" || tu["input"].(map[string]any)["a"] != float64(1) {
		t.Fatalf("tool_use: %v", tu)
	}
	tr := msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if tr["type"] != "tool_result" || tr["tool_use_id"] != "tu_1" || tr["content"] != "fallo" || tr["is_error"] != true {
		t.Fatalf("tool_result: %v", tr)
	}
}

func TestComplete_5xxAnd429AreUnavailable(t *testing.T) {
	for _, code := range []int{500, 503, 429} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.WriteHeader(code)
		}))
		_, err := anthropic.New("k", anthropic.WithBaseURL(srv.URL)).Complete(context.Background(), llm.Request{Model: "m"})
		srv.Close()
		if !errors.Is(err, llm.ErrUnavailable) {
			t.Fatalf("code %d: %v", code, err)
		}
		if calls != 1 {
			t.Fatalf("code %d: %d calls, want 1", code, calls)
		}
	}
}

func TestComplete_4xxIsNotUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(400) }))
	defer srv.Close()
	_, err := anthropic.New("k", anthropic.WithBaseURL(srv.URL)).Complete(context.Background(), llm.Request{Model: "m"})
	if err == nil || errors.Is(err, llm.ErrUnavailable) {
		t.Fatalf("want non-unavailable error, got %v", err)
	}
}

func TestComplete_RespectsContextDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := anthropic.New("k", anthropic.WithBaseURL(srv.URL)).Complete(ctx, llm.Request{Model: "m"})
	if !errors.Is(err, llm.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("did not honor deadline")
	}
}

func TestComplete_NeverLogsKey(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)

	const key = "sk-secret-123"
	for _, code := range []int{200, 500, 400} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(okBody))
		}))
		_, _ = anthropic.New(key, anthropic.WithBaseURL(srv.URL)).Complete(context.Background(), llm.Request{Model: "m"})
		srv.Close()
	}
	if strings.Contains(buf.String(), key) {
		t.Fatalf("key leaked in logs: %s", buf.String())
	}
}

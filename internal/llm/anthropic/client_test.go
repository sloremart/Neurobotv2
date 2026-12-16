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
	if gotReq["model"] != "m" || gotReq["system"].([]any)[0].(map[string]any)["text"] != "sys" || gotReq["max_tokens"].(float64) != 100 {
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

// captureServer guarda el cuerpo crudo de cada petición y responde, en orden, los cuerpos dados.
func captureServer(t *testing.T, replies ...string) (*httptest.Server, *[][]byte) {
	t.Helper()
	var bodies [][]byte
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, b)
		reply := okBody
		if n < len(replies) {
			reply = replies[n]
		}
		n++
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies
}

// Las herramientas y el sistema se cachean juntos: el sistema va como bloques y el último lleva
// cache_control efímero; ni las herramientas ni los mensajes llevan marca.
func TestComplete_CachesToolsAndSystem(t *testing.T) {
	srv, bodies := captureServer(t)
	_, err := anthropic.New("k", anthropic.WithBaseURL(srv.URL)).Complete(context.Background(), llm.Request{
		Model: "m", System: "instrucciones fijas",
		Messages: []llm.Message{{Role: "user", Text: "hola"}},
		Tools:    []llm.Tool{{Name: "t", Description: "d", Schema: json.RawMessage(`{"type":"object"}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		System []map[string]any `json:"system"`
		Tools  []map[string]any `json:"tools"`
		Msgs   []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal((*bodies)[0], &got); err != nil {
		t.Fatalf("system debe ser una lista de bloques: %v", err)
	}
	if len(got.System) != 1 || got.System[0]["type"] != "text" || got.System[0]["text"] != "instrucciones fijas" {
		t.Fatalf("system: %v", got.System)
	}
	cc, _ := got.System[0]["cache_control"].(map[string]any)
	if cc["type"] != "ephemeral" || len(cc) != 1 {
		t.Fatalf("cache_control del sistema: %v", got.System[0])
	}
	if _, ok := got.Tools[0]["cache_control"]; ok {
		t.Fatal("las herramientas no llevan marca propia (las cubre la del sistema)")
	}
	if _, ok := got.Msgs[0].Content[0]["cache_control"]; ok {
		t.Fatal("los mensajes no llevan marca")
	}
}

// Sin sistema no se manda el campo (ni una lista vacía).
func TestComplete_NoSystemOmitsField(t *testing.T) {
	srv, bodies := captureServer(t)
	if _, err := anthropic.New("k", anthropic.WithBaseURL(srv.URL)).Complete(context.Background(), llm.Request{Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains((*bodies)[0], []byte(`"system"`)) {
		t.Fatalf("sin sistema no va el campo: %s", (*bodies)[0])
	}
}

// El nivel de razonamiento va en output_config.effort; vacío = no se manda (el del modelo).
func TestComplete_Effort(t *testing.T) {
	srv, bodies := captureServer(t)
	c := anthropic.New("k", anthropic.WithBaseURL(srv.URL))
	if _, err := c.Complete(context.Background(), llm.Request{Model: "m", Effort: "low"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Complete(context.Background(), llm.Request{Model: "m"}); err != nil {
		t.Fatal(err)
	}
	var with map[string]any
	_ = json.Unmarshal((*bodies)[0], &with)
	oc, _ := with["output_config"].(map[string]any)
	if oc["effort"] != "low" || len(oc) != 1 {
		t.Fatalf("output_config: %v", with["output_config"])
	}
	if bytes.Contains((*bodies)[1], []byte("output_config")) || bytes.Contains((*bodies)[1], []byte("thinking")) {
		t.Fatalf("sin nivel no va output_config ni thinking: %s", (*bodies)[1])
	}
	if bytes.Contains((*bodies)[0], []byte("temperature")) || bytes.Contains((*bodies)[0], []byte("top_p")) {
		t.Fatal("no se mandan parámetros de muestreo")
	}
}

// Los bloques de pensamiento (con su firma) vuelven al modelo sin cambios, en el mismo orden y con
// los mismos bytes, dentro del turno del asistente que pidió la herramienta.
func TestComplete_ThinkingBlocksRoundTrip(t *testing.T) {
	blocks := []string{
		`{"type":"thinking","thinking":"","signature":"EqQBCkYIBxgCKkA+/x=="}`,
		`{"type":"redacted_thinking","data":"cifrado<&>=="}`,
		`{"type":"text","text":"Reviso <el menú> & sigo"}`,
		`{"type":"tool_use","id":"tu_1","name":"buscar","input":{"a":1}}`,
	}
	first := `{"content":[` + strings.Join(blocks, ",") + `],"stop_reason":"tool_use","usage":{"input_tokens":1,"output_tokens":1}}`
	srv, bodies := captureServer(t, first, okBody)
	c := anthropic.New("k", anthropic.WithBaseURL(srv.URL))
	resp, err := c.Complete(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: "user", Text: "hola"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "Reviso <el menú> & sigo" || len(resp.ToolCalls) != 1 || len(resp.Raw) != len(blocks) {
		t.Fatalf("resp: %+v", resp)
	}
	_, err = c.Complete(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{
		{Role: "user", Text: "hola"},
		{Role: "assistant", Text: resp.Text, ToolCalls: resp.ToolCalls, Raw: resp.Raw},
		{Role: "user", ToolResults: []llm.ToolResult{{CallID: "tu_1", Content: "ok"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Messages []struct {
			Role    string            `json:"role"`
			Content []json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal((*bodies)[1], &got); err != nil {
		t.Fatal(err)
	}
	asst := got.Messages[1]
	if asst.Role != "assistant" || len(asst.Content) != len(blocks) {
		t.Fatalf("turno del asistente: %s", (*bodies)[1])
	}
	for i, b := range blocks {
		if string(asst.Content[i]) != b {
			t.Fatalf("bloque %d cambió:\n got %s\nwant %s", i, asst.Content[i], b)
		}
	}
}

// Los tokens de la caché se leen del uso: escritos (cache_creation) y leídos (cache_read).
func TestComplete_ParsesCacheUsage(t *testing.T) {
	srv, _ := captureServer(t, `{"content":[{"type":"text","text":"hola"}],"stop_reason":"end_turn",`+
		`"usage":{"input_tokens":12,"output_tokens":7,"cache_creation_input_tokens":1500,"cache_read_input_tokens":3000}}`)
	r, err := anthropic.New("k", anthropic.WithBaseURL(srv.URL)).Complete(context.Background(), llm.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	want := llm.Usage{InputTokens: 12, OutputTokens: 7, CacheWriteTokens: 1500, CacheReadTokens: 3000}
	if r.Usage != want {
		t.Fatalf("uso = %+v, quiero %+v", r.Usage, want)
	}
}

// Un rechazo llega con su stop_reason y sin texto inventado.
func TestComplete_RefusalStopReason(t *testing.T) {
	srv, _ := captureServer(t, `{"content":[],"stop_reason":"refusal","stop_details":{"category":null},"usage":{"input_tokens":5,"output_tokens":0}}`)
	r, err := anthropic.New("k", anthropic.WithBaseURL(srv.URL)).Complete(context.Background(), llm.Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if r.StopReason != "refusal" || r.Text != "" || len(r.ToolCalls) != 0 {
		t.Fatalf("resp: %+v", r)
	}
}

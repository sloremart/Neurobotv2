package bird

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// textServer contesta con los estados dados, uno por POST (el último se repite), y guarda los textos.
func textServer(t *testing.T, statuses ...int) (*Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var texts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Body struct {
				Text struct {
					Text string `json:"text"`
				} `json:"text"`
			} `json:"body"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Body.Text.Text == "" {
			_, _ = w.Write([]byte(`{}`)) // la búsqueda de la conversación, que no es un envío
			return
		}
		mu.Lock()
		defer mu.Unlock()
		status := statuses[min(len(texts), len(statuses)-1)]
		texts = append(texts, in.Body.Text.Text)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"id":"m1"}`))
	}))
	t.Cleanup(srv.Close)
	return NewClientForTest(srv.URL), func() []string { mu.Lock(); defer mu.Unlock(); return texts }
}

func TestSendLongText_SendsThePartsInOrder(t *testing.T) {
	c, sent := textServer(t, http.StatusOK)
	a, b := strings.Repeat("a", 3000), strings.Repeat("b", 3000)
	if err := c.SendLongText("+573001234567", "", a+"\n"+b); err != nil {
		t.Fatal(err)
	}
	if got := sent(); len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("envíos = %d", len(got))
	}
}

func TestSendLongText_ShortIsASingleSend(t *testing.T) {
	c, sent := textServer(t, http.StatusOK)
	if err := c.SendLongText("+573001234567", "", "hola"); err != nil || len(sent()) != 1 {
		t.Fatalf("err = %v, envíos = %d", err, len(sent()))
	}
}

// Un rechazo permanente (ventana cerrada, número inválido) valdría para todas las partes: no se paga la segunda.
func TestSendLongText_StopsAtAPermanentError(t *testing.T) {
	c, sent := textServer(t, http.StatusUnprocessableEntity)
	err := c.SendLongText("+573001234567", "", strings.Repeat("a", 3000)+"\n"+strings.Repeat("b", 3000))
	if err == nil || len(sent()) != 1 {
		t.Fatalf("err = %v, envíos = %d, want error y 1", err, len(sent()))
	}
}

// Un fallo transitorio en una parte no deja al paciente sin las demás, y el error se devuelve.
func TestSendLongText_KeepsGoingAfterATransientError(t *testing.T) {
	c, sent := textServer(t, http.StatusRequestTimeout, http.StatusOK)
	err := c.SendLongText("+573001234567", "", strings.Repeat("a", 3000)+"\n"+strings.Repeat("b", 3000))
	if err == nil || len(sent()) != 2 {
		t.Fatalf("err = %v, envíos = %d, want error y 2", err, len(sent()))
	}
}

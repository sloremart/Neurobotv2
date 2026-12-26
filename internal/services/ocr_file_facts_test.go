package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Una lectura sin procedimientos dice qué archivo era: sin el tipo y el tamaño no se sabe por qué salió vacía.
func TestAnalyzeDocument_ReportsFileTypeAndSize(t *testing.T) {
	_, svc := newRecordingOpenAI(t, `{"cups": []}`)
	jpg := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, make([]byte, 96)...)
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/nota.txt" {
			_, _ = w.Write([]byte("hola"))
			return
		}
		_, _ = w.Write(jpg)
	}))
	defer files.Close()

	for _, c := range []struct {
		path, fileType, cause string
		size                  int
	}{
		{"/orden.jpg", "image/jpeg", "", 100},
		{"/nota.txt", "text/plain; charset=utf-8", "formato_no_soportado", 4},
	} {
		res, err := svc.AnalyzeDocument(context.Background(), files.URL+c.path)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Cups) != 0 || res.Error != c.cause || res.FileType != c.fileType || res.FileBytes != c.size {
			t.Errorf("%s: resultado = %+v, quería tipo %q y %d bytes", c.path, res, c.fileType, c.size)
		}
	}
}

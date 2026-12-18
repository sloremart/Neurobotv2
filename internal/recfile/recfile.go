// Package recfile guarda grabaciones en disco y limpia los errores de sus descargas. Lo comparten las del IVR
// (Telnyx) y las del canal de voz de Bird.
package recfile

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Save baja un mp3 a <dir>/AAAA/MM/<hash de name>.mp3. Escribe a un temporal y renombra: un archivo con su nombre
// final siempre está completo.
func Save(dir string, at time.Time, name string, download func(io.Writer) (int64, error)) (string, int64, error) {
	if at.IsZero() {
		at = time.Now()
	}
	folder := filepath.Join(dir, at.Format("2006"), at.Format("01"))
	if err := os.MkdirAll(folder, 0o750); err != nil {
		return "", 0, err
	}
	sum := sha256.Sum256([]byte(name))
	path := filepath.Join(folder, hex.EncodeToString(sum[:])[:32]+".mp3")
	tmp, err := os.CreateTemp(folder, ".rec-*.tmp")
	if err != nil {
		return "", 0, err
	}
	n, err := download(tmp)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return "", 0, err
	}
	return path, n, nil
}

// signedQuery es la parte firmada de un enlace de descarga (X-Amz-Signature…): da acceso a la grabación.
var signedQuery = regexp.MustCompile(`\?[^\s"']*`)

// ErrText es el texto de un error sin los parámetros firmados de los enlaces que trae (url.Error los incluye).
func ErrText(err error) string { return signedQuery.ReplaceAllString(err.Error(), "") }

package bench

import (
	"os"
	"path/filepath"
	"testing"
)

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Una carpeta que aún no existe bajo un enlace simbólico que apunta al repositorio también está
// dentro: se resuelve el antepasado más profundo que existe y se le suma el resto.
func TestTranscriptsDir_SymlinkToRepoWithMissingTail(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "enlace")
	if err := os.Symlink(root, link); err != nil {
		t.Skipf("este sistema no deja crear enlaces simbólicos: %v", err)
	}
	for _, v := range []string{link, filepath.Join(link, "nueva"), filepath.Join(link, "nueva", "otra")} {
		if _, err := TranscriptsDirFromEnv(v); err == nil {
			t.Errorf("%q apunta dentro del repositorio: debe ser un error", v)
		}
	}
}

// Un worktree dentro de la copia principal (o en otro sitio, con su .git apuntando a la carpeta común):
// la carpeta del repositorio principal también se rechaza, no solo la del módulo.
func TestTranscriptsDir_ParentRepositoryOfWorktree(t *testing.T) {
	base := t.TempDir()
	// Copia principal con un worktree anidado.
	main := filepath.Join(base, "principal")
	if err := os.MkdirAll(filepath.Join(main, ".git", "worktrees", "wt"), 0o700); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(main, ".git", "worktrees", "wt", "commondir"), "../..\n")
	nested := filepath.Join(main, ".claude", "worktrees", "wt")
	mustWrite(t, filepath.Join(nested, "go.mod"), "module x\n")
	mustWrite(t, filepath.Join(nested, ".git"), "gitdir: "+filepath.Join(main, ".git", "worktrees", "wt")+"\n")
	// Worktree FUERA de la copia principal: solo su .git lleva a ella.
	far := filepath.Join(base, "lejos", "wt")
	mustWrite(t, filepath.Join(far, "go.mod"), "module x\n")
	mustWrite(t, filepath.Join(far, ".git"), "gitdir: "+filepath.Join(main, ".git", "worktrees", "wt")+"\n")

	for _, wd := range []string{nested, far} {
		for _, v := range []string{filepath.Join(main, "salida"), filepath.Join(main, "docs", "nueva"), filepath.Join(wd, "x")} {
			if _, err := transcriptsDir(v, wd); err == nil {
				t.Errorf("trabajo en %s: %q está dentro de un repositorio: debe ser un error", wd, v)
			}
		}
		out := filepath.Join(base, "fuera", "transcripciones")
		if dir, err := transcriptsDir(out, wd); err != nil || dir == "" {
			t.Errorf("trabajo en %s: fuera de los repositorios: %q %v", wd, dir, err)
		}
	}
}

// WriteTranscripts vuelve a comprobar la carpeta: dentro del repositorio no escribe ni la crea.
func TestWriteTranscripts_RefusesInsideRepository(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "tmp-transcripciones-prueba")
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if _, err := (Report{Model: "m"}).WriteTranscripts(dir); err == nil {
		t.Fatal("dentro del repositorio debe ser un error")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("no debe crear la carpeta dentro del repositorio")
	}
}

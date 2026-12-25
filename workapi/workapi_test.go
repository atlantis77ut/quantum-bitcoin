package workapi

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReadToken(t *testing.T) {
	dir := t.TempDir()
	good := strings.Repeat("a1", 32)
	write := func(name, text string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, mode := range []os.FileMode{0o600, 0o640} {
		if got, err := ReadToken(write("iyi", good+"\n", mode)); err != nil || got != good {
			t.Fatalf("izin %o: %q %v", mode, got, err)
		}
	}
	bad := map[string]string{
		"kısa":   write("kisa", strings.Repeat("a", 31), 0o600),
		"boş":    write("bos", "", 0o600),
		"uzun":   write("uzun", strings.Repeat("a", 257), 0o600),
		"boşluk": write("bosluk", good+" "+good, 0o600),
		"ascii":  write("ascii", good+"ş", 0o600),
		"yok":    filepath.Join(dir, "yok"),
		"dizin":  dir,
	}
	if runtime.GOOS != "windows" {
		bad["herkese açık"] = write("acik", good, 0o644)
	}
	for name, path := range bad {
		_, err := ReadToken(path)
		if !errors.Is(err, ErrToken) {
			t.Errorf("%s: hata %v", name, err)
		} else if strings.Contains(err.Error(), good) {
			t.Errorf("%s: hata metni anahtarı içeriyor", name)
		}
	}
}

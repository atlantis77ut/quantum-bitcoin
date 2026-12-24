package core

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Uzlaşma kodu adres metnini görmez (kullanıcı kararı 2026-12-24): zincirde hesap kimliği dolaşır,
// adres (Bech32m, ağ öneki) yalnızca metin katmanındadır. Bu sınama kuralı içe aktarmalar
// üzerinden korur: core paketinin ve onun bağımlı olduğu modül içi paketlerin sınama dışı hiçbir
// dosyası address paketini içe aktaramaz. Sınama dosyaları aktarabilir (reddedilecek girdileri
// kurmak için; accountid_test.go).
func TestCoreDoesNotImportAddress(t *testing.T) {
	const module, banned = "quantum-bitcoin", "quantum-bitcoin/address"
	seen := map[string]bool{}
	var visit func(pkg string, via []string)
	visit = func(pkg string, via []string) {
		if seen[pkg] {
			return
		}
		seen[pkg] = true
		via = append(append([]string(nil), via...), pkg)
		dir := filepath.Join("..", filepath.FromSlash(strings.TrimPrefix(pkg, module+"/")))
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("%s okunamadı: %v", pkg, err)
		}
		files := 0
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			// Derleme etiketine bakılmaz: hangi platformda derlenirse derlensin hiçbir dosya aktaramaz.
			f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			files++
			for _, imp := range f.Imports {
				path, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					t.Fatalf("%s/%s: içe aktarma yolu çözülemedi: %v", pkg, name, err)
				}
				if path == banned {
					t.Errorf("%s/%s address paketini içe aktarıyor (%s)", pkg, name, strings.Join(via, " → "))
				}
				if strings.HasPrefix(path, module+"/") {
					visit(path, via)
				}
			}
		}
		if files == 0 {
			t.Fatalf("%s paketinde Go dosyası bulunamadı (%s)", pkg, dir)
		}
	}
	visit(module+"/core", nil)
	// Tarama gerçekten bağımlılıkları dolaştı: core, hesap kimliğini crypto paketinden alır.
	if !seen[module+"/crypto"] || len(seen) < 2 {
		t.Fatalf("bağımlılık taraması crypto paketine ulaşmadı: %v", seen)
	}
	// address paketi var ve taranabilir: adı ya da yeri değişirse bu sınama sessizce boşa düşmesin.
	if _, err := os.Stat(filepath.Join("..", "address", "address.go")); err != nil {
		t.Fatalf("address paketi beklenen yerde değil: %v", err)
	}
}

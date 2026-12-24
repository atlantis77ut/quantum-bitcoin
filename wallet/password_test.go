package wallet

import (
	"errors"
	"testing"
)

func TestCheckNewPassword(t *testing.T) {
	for _, ok := range []string{"dogru at pil zimba", "123456789012", "Aa1! ~{}|\\\"'`;", "            "} {
		if err := CheckNewPassword([]byte(ok)); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for name, bad := range map[string]string{
		"boş":             "",
		"on bir karakter": "12345678901",
		"Türkçe harf":     "çok gizli parola 1",
		"sekme":           "parola\tparola 12",
		"satır sonu":      "parola parola 12\n",
		"DEL":             "parola parola 12\x7f",
		"sıfır baytı":     "parola parola 12\x00",
	} {
		if err := CheckNewPassword([]byte(bad)); !errors.Is(err, ErrBadPassword) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPasswordFromFile(t *testing.T) {
	for content, want := range map[string]string{
		"dogru at pil zimba\n":   "dogru at pil zimba",
		"dogru at pil zimba\r\n": "dogru at pil zimba",
		"dogru at pil zimba":     "dogru at pil zimba",
		"  bosluklu parola  \n":  "  bosluklu parola  ",
		"kisa\n":                 "kisa",
	} {
		got, err := PasswordFromFile([]byte(content))
		if err != nil || string(got) != want {
			t.Errorf("%q: %q, %v; beklenen %q", content, got, err, want)
		}
	}
	for name, content := range map[string]string{
		"boş dosya":           "",
		"yalnızca satır sonu": "\n",
		"yalnızca CRLF":       "\r\n",
		"iki satır":           "parola\nparola\n",
		"sonda boş satır":     "parola\n\n",
		"BOM":                 "\xef\xbb\xbfparola\n",
		"sekme":               "parola\tparola\n",
		"Türkçe harf":         "şifre\n",
	} {
		if got, err := PasswordFromFile([]byte(content)); !errors.Is(err, ErrBadPassword) || got != nil {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}

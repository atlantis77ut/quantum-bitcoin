package network

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"quantum-bitcoin/core"
)

// Zincirin medyanı yerel saatin FTL kadar önündeyken (regtest'te hızlı kazımın vardığı durum) madenci
// saat ilerledikçe kazar, aralarda bekler: hiçbir bloğu reddedilmez, düğüm geride sayılmaz, bekleme
// günlüğe en çok bir kez yazılır ve durdurma beklemeyi keser.
func TestMinerAtFutureLimit(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	bc, addr := newChain(t), minerAddr(t)
	atLimit := false
	for deadline := time.Now().Add(30 * time.Second); !atLimit && time.Now().Before(deadline); {
		tmpl, err := bc.NewTemplate(nil, addr)
		if errors.Is(err, core.ErrMinerTimeAhead) {
			atLimit = true
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		tmpl.Block.Timestamp = time.Now().Unix() + core.MaxFutureDrift
		b, err := bc.Mine(tmpl, nil)
		if errors.Is(err, core.ErrMinerTimeAhead) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := bc.SubmitBlock(b); err != nil {
			t.Fatal(err)
		}
	}
	if !atLimit {
		t.Fatal("medyan sınıra ulaşmadı")
	}

	m, err := NewMiner(NewP2PServer("127.0.0.1:0", bc), addr)
	if err != nil {
		t.Fatal(err)
	}
	halt := runMiner(t, m)
	// Sınırda saniyeye yaklaşık 6 blok sığar (medyan 6 blokta 1 sn ilerler): 13 blok birkaç bekleyiş ister.
	for deadline := time.Now().Add(30 * time.Second); m.mined.Load() < 13 && time.Now().Before(deadline); {
		if n := bc.BehindBlocks(); n != 0 {
			t.Fatalf("düğüm %d blok geride sayıldı", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
	start := time.Now()
	halt()
	if d := time.Since(start); d > timeAheadWait/2 {
		t.Fatalf("durdurma beklemeyi kesmedi: %v", d)
	}
	if n := m.mined.Load(); n < 13 {
		t.Fatalf("kazım sürmedi: %d blok", n)
	}
	out := buf.String()
	if strings.Contains(out, "level=ERROR") || strings.Contains(out, "zincire eklenemedi") {
		t.Fatalf("kazılan blok reddedildi:\n%s", out)
	}
	if n := strings.Count(out, "saat yetişene ya da uç değişene kadar"); n > 1 {
		t.Fatalf("bekleme %d kez günlüğe yazıldı, beklenen en çok 1", n)
	}
}

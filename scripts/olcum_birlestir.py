"""Ölçüm parçalarını tek rapora birleştirir ve doğrular (scripts/gpu-olcum.sh çağırır).

Kullanım: python3 -I olcum_birlestir.py CIKTI GPU_JSON CPU_JSON "UNAME -SR" LIBOQS_SURUMU

Şema 2: Autolykos v2 ölçümü. Parçalar ağın tablo boyunu (pow_table_size) taşır; hashrate tablo boyuna
bağlıdır. Eski SHA256d çekirdeğinin A/B ölçümü kaldırıldı (docs/MAINNET-ONCESI.md madde 7, B).

Doğrulama başarısızsa rapor yazılmaz ve çıkış kodu 1 olur: yanlış biçimli ya da anlamsız bir
sayı sessizce yayımlanmasın.

Özet satırları ölçülen hashrate'te bir bloğun beklenen süresini de söyler. Başlangıç hedefi hashrate'ten
blok aralığını verecek biçimde seçilir ama mainnet tavanına kırpılır (core/target.go LaunchTargets):
tavanın gerektirdiğinden yavaş bir kartta süre blok aralığından uzundur ve betik bunu uyarıyla söyler.
Betik blok aralığını bilmez ve yazmaz (tek kaynağı core/params.go'dur; lansman aracı günlüğüne yazar).
Bunlar yalnızca çıktıdır: rapora girmez, hiçbir ölçümü reddetmez.
"""

import json
import math
import re
import sys

HEX_BITS = re.compile(r"^0x[0-9a-f]{8}$")
BENCH_SCHEMA = 2  # parçaların şeması (benchreport.go benchReportSchema)
REPORT_SCHEMA = 2  # birleşik raporun şeması (genesismine.go measurementReportSchema)
MAINNET_TABLE_SIZE = 1 << 26  # core/params.go powTableSize; lansman aracı yalnızca bunu kabul eder


def compact_target(bits):
    """Compact hedefi ("0x1d00ffff" biçiminde) tamsayıya çevirir (core/target.go compactToBig).

    İşaret biti kurulu, mantisi sıfır ya da değeri sıfır olan hedef için None döner.
    """
    v = int(bits, 16)
    size, mantissa = v >> 24, v & 0x007FFFFF
    if v & 0x00800000 or mantissa == 0:
        return None
    target = mantissa >> (8 * (3 - size)) if size <= 3 else mantissa << (8 * (size - 3))
    return target if target > 0 else None


def expected_seconds(bits, rate):
    """bits hedefinde, saniyede rate denemeyle bir bloğun (genesis dahil) beklenen arama süresi (sn).

    İş ispatı isabet <= hedef kuralıdır ve isabet 256 bitte düzgün dağılır: bir deneme
    (hedef + 1) / 2^256 olasılıkla tutar, beklenen deneme sayısı bunun tersidir. Lansman aracı aynı
    hesabı günlüğüne yazar (genesismine.go launchSearchSeconds). Hedef çözülemiyorsa None döner.
    """
    target = compact_target(bits)
    if target is None or target >= 1 << 256:
        return None
    return (1 << 256) / (target + 1) / rate


def fail(msg):
    print("HATA: " + msg, file=sys.stderr)
    sys.exit(1)


def load(path):
    try:
        with open(path, encoding="utf-8") as f:
            return json.load(f)
    except (OSError, ValueError) as e:
        fail("%s okunamadı: %s" % (path, e))


def positive(name, v):
    if not isinstance(v, (int, float)) or isinstance(v, bool) or not math.isfinite(v) or v <= 0:
        fail("%s pozitif sonlu bir sayı değil: %r" % (name, v))


def check_bench(name, r, backend):
    if r.get("schema") != BENCH_SCHEMA:
        fail("%s: bilinmeyen şema %r" % (name, r.get("schema")))
    if r.get("backend") != backend:
        fail("%s: arka uç %r, beklenen %r" % (name, r.get("backend"), backend))
    runs = r.get("runs_hash_per_sec")
    if not isinstance(runs, list) or not runs:
        fail("%s: ölçüm listesi boş" % name)
    for i, v in enumerate(runs):
        positive("%s ölçüm %d" % (name, i), v)
    for k in ("median_hash_per_sec", "min_hash_per_sec", "max_hash_per_sec"):
        positive("%s %s" % (name, k), r.get(k))
    if not r["min_hash_per_sec"] <= r["median_hash_per_sec"] <= r["max_hash_per_sec"]:
        fail("%s: en düşük ≤ ortanca ≤ en yüksek değil" % name)
    for k in ("mainnet_start_bits", "mainnet_floor_bits"):
        if not HEX_BITS.match(str(r.get(k, ""))):
            fail("%s: %s 0x ile 8 hex hane değil: %r" % (name, k, r.get(k)))
    if not r.get("commit") or not r.get("reproduce"):
        fail("%s: commit ya da yeniden üretme komutu yok" % name)
    n = r.get("pow_table_size")
    if not isinstance(n, int) or isinstance(n, bool) or n <= 0:
        fail("%s: tablo boyu pozitif bir tamsayı değil: %r" % (name, n))


def main():
    if len(sys.argv) != 6:
        fail("kullanım: olcum_birlestir.py CIKTI GPU_JSON CPU_JSON UNAME LIBOQS")
    out, gpu_path, cpu_path, uname, liboqs = sys.argv[1:]
    gpu, cpu = load(gpu_path), load(cpu_path)

    check_bench("GPU", gpu, "gpu")
    check_bench("CPU", cpu, "cpu")
    dev = gpu.get("device")
    if not isinstance(dev, dict):
        fail("GPU raporunda aygıt bilgisi yok")
    if dev.get("type") != "GPU" and not gpu.get("non_gpu_allowed"):
        fail("aygıt türü %r, GPU değil ve izin verilmemiş" % dev.get("type"))
    if not re.match(r"^[0-9a-f]{64}$", str(gpu.get("kernel_sha256", ""))):
        fail("çekirdek özeti eksik")
    if gpu.get("commit") != cpu.get("commit"):
        fail("GPU ve CPU ölçümleri farklı commit'lerden")
    if gpu.get("network") != cpu.get("network") or gpu["pow_table_size"] != cpu["pow_table_size"]:
        fail("GPU ve CPU ölçümleri farklı ağlarda (%r, %r)" % (gpu.get("network"), cpu.get("network")))

    report = {
        "schema": REPORT_SCHEMA,
        "not": "KuantBTC hashrate ölçümü (docs/GPU-OLCUM.md). Rakamlar ortanca; ilk ölçüm ısınma olarak atıldı.",
        "gpu_hashrate_mi": dev.get("type") == "GPU" and not gpu.get("non_gpu_allowed"),
        "temiz_agac": not (gpu.get("modified") or cpu.get("modified")),
        "kernel": uname,
        "liboqs": liboqs,
        "gpu": gpu,
        "cpu": cpu,
    }
    with open(out, "w", encoding="utf-8") as f:
        json.dump(report, f, ensure_ascii=False, indent=2)
        f.write("\n")
    print("GPU ortanca: %.4g hash/sn (yayılım %%%.1f), CPU ortanca (tablosuz): %.4g hash/sn, ağ %s, tablo %d eleman"
          % (gpu["median_hash_per_sec"], gpu.get("spread_pct", 0), cpu["median_hash_per_sec"], gpu.get("network"),
             gpu["pow_table_size"]))
    print("Mainnet önerisi: başlangıç %s, taban %s" % (gpu["mainnet_start_bits"], gpu["mainnet_floor_bits"]))
    seconds = expected_seconds(gpu["mainnet_start_bits"], gpu["median_hash_per_sec"])
    if seconds is None:
        print("UYARI: başlangıç hedefi (%s) çözülemedi; bir bloğun beklenen süresi hesaplanamadı." % gpu["mainnet_start_bits"])
    else:
        print("Bu hedefte ve ölçülen hashrate'te bir bloğun (genesis dahil) beklenen süresi: %.0f sn" % seconds)
    if gpu["mainnet_start_bits"] == gpu["mainnet_floor_bits"]:
        # LaunchTargets tabanı min(başlangıç · 2^16, tavan) seçer: ikisi ancak başlangıç tavandaysa eşittir.
        print("UYARI: başlangıç hedefi mainnet tavanında (başlangıç = taban): hedefi ölçülen hashrate değil tavan belirler. "
              "Genesis aramasının ve sonraki her bloğun bu kartla beklenen süresi yukarıdaki süredir (blok aralığına eşit "
              "olması gerekmez); zorluk bu hedeften kolaya inemez.")
    if not report["temiz_agac"]:
        print("UYARI: derlenen ağaçta commit edilmemiş değişiklik vardı; bu rapor yayımlanmamalı, temiz commit'te yeniden ölçün.")
    if gpu["pow_table_size"] != MAINNET_TABLE_SIZE:
        print("UYARI: ölçüm mainnet'in tablo boyuyla (%d) yapılmadı; lansman aracı bu raporu kabul etmez." % MAINNET_TABLE_SIZE)
    if gpu.get("spread_pct", 0) > 10:
        print("UYARI: GPU ölçümleri arasında yayılım %%%.1f; makineyi boşaltıp yeniden ölçün." % gpu["spread_pct"])


if __name__ == "__main__":
    main()

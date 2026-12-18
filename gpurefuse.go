package main

import "strings"

// gpuPowFragment reddin sabit parçasıdır: loglarda ve CI'daki uçtan uca adımda bu metin aranır
// (yalnızca ASCII; JSON log kaçışlarından etkilenmez).
const gpuPowFragment = "Autolykos v2 GPU arka ucu"

// gpuPowRefusal GPU'ya bağlı kiplerin (-mine-gpu, -mine-genesis, -launch-preflight) neden
// çalıştırılmadığını söyleyen hata metnidir; hiçbiri istenmediyse boş döner.
//
// PoW geçişinin ara durumudur (docs/MAINNET-ONCESI.md madde 7, A2b). Zincirin iş ispatı Autolykos
// v2'dir; düğüme bağlı tek OpenCL arka ucu (gpu.Open, gpu/opencl.go) ise eski SHA256d çekirdeğidir ve
// bu zincir için geçerli nonce bulamaz. Çalışmasına izin verilseydi kazımda her bulgusu CPU
// doğrulamasında düşer (düğüm sessizce işlemciye dönerdi), ölçüm kipi başka bir algoritmanın hızını
// zincirin hashrate'i diye raporlar, genesis kazımı ve ön-uçuşu da aynı çekirdekle yanlış sonuç
// verirdi. Bu kipler o yüzden hiçbir şey açılmadan, yazılmadan ve ölçülmeden reddedilir.
//
// Autolykos v2 arka ucu (gpu.OpenAutolykos) bağlanınca bu dosya, sınaması ve main.go'daki çağrısı
// silinir; aynı değişiklik CI'da bu ret yüzünden kapatılan uçtan uca denetimleri geri getirir
// (.github/workflows/ci.yml'deki iki ret adımının yorumunda sayılıdır). Etkilenmeyenler: -gpu-list,
// işlemciyle kazım (-mine) ve işlemci ölçümü (-bench-hashrate).
func gpuPowRefusal(mineGPU, mineGenesis, launchPreflight bool) string {
	var flags []string
	if mineGPU {
		flags = append(flags, "-mine-gpu")
	}
	if mineGenesis {
		flags = append(flags, "-mine-genesis")
	}
	if launchPreflight {
		flags = append(flags, "-launch-preflight")
	}
	if len(flags) == 0 {
		return ""
	}
	return strings.Join(flags, ", ") + " kullanılamıyor: zincirin iş ispatı Autolykos v2'dir, bağlı OpenCL arka ucu ise " +
		"eski SHA256d çekirdeğidir ve geçerli nonce bulamaz; " + gpuPowFragment + " bağlanana kadar GPU ile kazım, " +
		"GPU ölçümü ve genesis kazımı kapalıdır (docs/MAINNET-ONCESI.md madde 7)"
}

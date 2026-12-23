// Autolykos v2 için tablo kurma ve tarama çekirdekleri (OpenCL 1.2).
//
// Fonksiyon Ergo'nun Autolykos v2'sidir (normatif kaynak: ergoplatform/ergo,
// AutolykosPowScheme.scala); doğrulayıcı karşılığı core/autolykos.go'dur ve bu çekirdeğin her
// çıktısı onunla yeniden doğrulanır. Zincire özgü olan N, M ve tablo tohumu (h) burada
// sabitlenmez; konak verir.
//
// Tablo: eleman j, Blake2b256(j (4 bayt, büyük-endian) ‖ h (4) ‖ M (8192))'nin 32 baytıdır ve
// Blake2b'nin dört çıktı sözcüğü olarak saklanır (bayt 0 saklanır ama elemana girmez: eleman son
// 31 bayttır). Tablo en çok 8 eşit parçaya bölünür: tek ayırmanın boyu aygıtın sınırını
// (CL_DEVICE_MAX_MEM_ALLOC_SIZE) aşmasın. Parça boyu 2^shift elemandır; kullanılmayan parça
// argümanlarına ilk parça verilir.
//
// build   bir parçanın [ofset, ofset + sayı) elemanlarını kurar (iş öğesi gid, base + gid
//         indeksli elemanı parçanın gid'inci yerine yazar; konak dilimleri ofsetle verir).
// scan    start + gid nonce'unu dener; isabet <= hedef ise ve bayrağı ilk çeviren oysa
//         out[1..2]'ye nonce'u, out[3..10]'a isabeti (8 büyük-endian sözcük) yazar.
// hits    her nonce'un isabetini res'e yazar (testler ve çapraz denetim içindir).
//
// job: msg'nin dört küçük-endian sözcüğü (job[0..3]) ve hedefin dört büyük-endian sözcüğü
// (job[4] en anlamlı). mw: M'nin 1024 küçük-endian sözcüğü.

#define ROTR64(x, n) rotate((ulong)(x), (ulong)(64u - (n)))

#define B2B_IV0 0x6a09e667f3bcc908UL
#define B2B_IV1 0xbb67ae8584caa73bUL
#define B2B_IV2 0x3c6ef372fe94f82bUL
#define B2B_IV3 0xa54ff53a5f1d36f1UL
#define B2B_IV4 0x510e527fade682d1UL
#define B2B_IV5 0x9b05688c2b3e6c1fUL
#define B2B_IV6 0x1f83d9abfb41bd6bUL
#define B2B_IV7 0x5be0cd19137e2179UL
// 32 baytlık çıktı, anahtarsız: parametre bloğunun ilk sözcüğü 0x01010020.
#define B2B_H0 (B2B_IV0 ^ 0x01010020UL)

#define B2B_G(a, b, c, d, x, y)      \
	{                                \
		a += b + (x);                \
		d = ROTR64(d ^ a, 32u);      \
		c += d;                      \
		b = ROTR64(b ^ c, 24u);      \
		a += b + (y);                \
		d = ROTR64(d ^ a, 16u);      \
		c += d;                      \
		b = ROTR64(b ^ c, 63u);      \
	}

#define B2B_ROUND(s0, s1, s2, s3, s4, s5, s6, s7, s8, s9, s10, s11, s12, s13, s14, s15) \
	{                                                                                   \
		B2B_G(v0, v4, v8, v12, m[s0], m[s1]);                                           \
		B2B_G(v1, v5, v9, v13, m[s2], m[s3]);                                           \
		B2B_G(v2, v6, v10, v14, m[s4], m[s5]);                                          \
		B2B_G(v3, v7, v11, v15, m[s6], m[s7]);                                          \
		B2B_G(v0, v5, v10, v15, m[s8], m[s9]);                                          \
		B2B_G(v1, v6, v11, v12, m[s10], m[s11]);                                        \
		B2B_G(v2, v7, v8, v13, m[s12], m[s13]);                                         \
		B2B_G(v3, v4, v9, v14, m[s14], m[s15]);                                         \
	}

// b2b_compress Blake2b sıkıştırma fonksiyonudur (RFC 7693): t o ana kadar işlenen bayt sayısı
// (128 bitlik sayacın alt yarısı; üst yarı burada hep 0'dır), last son blokta ~0, değilse 0.
static inline void b2b_compress(ulong *h, const ulong *m, const ulong t, const ulong last)
{
	ulong v0 = h[0], v1 = h[1], v2 = h[2], v3 = h[3];
	ulong v4 = h[4], v5 = h[5], v6 = h[6], v7 = h[7];
	ulong v8 = B2B_IV0, v9 = B2B_IV1, v10 = B2B_IV2, v11 = B2B_IV3;
	ulong v12 = B2B_IV4 ^ t, v13 = B2B_IV5, v14 = B2B_IV6 ^ last, v15 = B2B_IV7;

	B2B_ROUND(0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15);
	B2B_ROUND(14, 10, 4, 8, 9, 15, 13, 6, 1, 12, 0, 2, 11, 7, 5, 3);
	B2B_ROUND(11, 8, 12, 0, 5, 2, 15, 13, 10, 14, 3, 6, 7, 1, 9, 4);
	B2B_ROUND(7, 9, 3, 1, 13, 12, 11, 14, 2, 6, 5, 10, 4, 0, 15, 8);
	B2B_ROUND(9, 0, 5, 7, 2, 4, 10, 15, 14, 1, 11, 12, 6, 8, 3, 13);
	B2B_ROUND(2, 12, 6, 10, 0, 11, 8, 3, 4, 13, 7, 5, 15, 14, 1, 9);
	B2B_ROUND(12, 5, 1, 15, 14, 13, 4, 10, 0, 7, 6, 3, 9, 2, 8, 11);
	B2B_ROUND(13, 11, 7, 14, 12, 1, 3, 9, 5, 0, 15, 4, 8, 6, 2, 10);
	B2B_ROUND(6, 15, 14, 9, 11, 3, 0, 8, 12, 2, 13, 7, 1, 4, 10, 5);
	B2B_ROUND(10, 2, 8, 4, 7, 6, 1, 5, 15, 11, 9, 14, 3, 12, 13, 0);
	B2B_ROUND(0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15);
	B2B_ROUND(14, 10, 4, 8, 9, 15, 13, 6, 1, 12, 0, 2, 11, 7, 5, 3);

	h[0] ^= v0 ^ v8;
	h[1] ^= v1 ^ v9;
	h[2] ^= v2 ^ v10;
	h[3] ^= v3 ^ v11;
	h[4] ^= v4 ^ v12;
	h[5] ^= v5 ^ v13;
	h[6] ^= v6 ^ v14;
	h[7] ^= v7 ^ v15;
}

static inline void b2b_init(ulong *h)
{
	h[0] = B2B_H0;
	h[1] = B2B_IV1;
	h[2] = B2B_IV2;
	h[3] = B2B_IV3;
	h[4] = B2B_IV4;
	h[5] = B2B_IV5;
	h[6] = B2B_IV6;
	h[7] = B2B_IV7;
}

static inline uint bswap32(const uint x)
{
	return rotate(x & 0x00ff00ffu, 24u) | rotate(x & 0xff00ff00u, 8u);
}

static inline ulong bswap64(const ulong x)
{
	return ((ulong)bswap32((uint)x) << 32) | (ulong)bswap32((uint)(x >> 32));
}

#define AK_TABLES                                                                 \
	__global const ulong *t0, __global const ulong *t1, __global const ulong *t2, \
		__global const ulong *t3, __global const ulong *t4, __global const ulong *t5, \
		__global const ulong *t6, __global const ulong *t7
#define AK_TABLE_ARGS t0, t1, t2, t3, t4, t5, t6, t7

// ak_elem idx'inci elemanın dört sözcüğünün adresidir.
static inline const __global ulong *ak_elem(const uint idx, const uint shift, AK_TABLES)
{
	const uint c = idx >> shift;
	const __global ulong *t = c == 0u ? t0 : c == 1u ? t1 : c == 2u ? t2 : c == 3u ? t3
		: c == 4u ? t4 : c == 5u ? t5 : c == 6u ? t6 : t7;
	return t + 4u * (size_t)(idx & ((1u << shift) - 1u));
}

// ak_hit nonce'un isabetini Blake2b'nin dört çıktı sözcüğü olarak hit'e yazar (isabetin bayt
// dizisi bu sözcüklerin küçük-endian yazımıdır).
static inline void ak_hit(const ulong nonce, __global const ulong *job, const uint n, const uint shift,
	AK_TABLES, ulong *hit)
{
	const ulong s0 = job[0], s1 = job[1], s2 = job[2], s3 = job[3];
	const ulong s4 = bswap64(nonce); // nonce'un büyük-endian baytlarının küçük-endian sözcüğü
	ulong h[8];
	ulong m[16];
	int k;

	// 1. i = (Blake2b256(msg ‖ nonce)'un son 8 baytı, büyük-endian) mod N.
	m[0] = s0;
	m[1] = s1;
	m[2] = s2;
	m[3] = s3;
	m[4] = s4;
	for (k = 5; k < 16; k++) m[k] = 0UL;
	b2b_init(h);
	b2b_compress(h, m, 40UL, ~0UL);
	const uint i = (uint)(bswap64(h[3]) % (ulong)n);

	// 2. f = i'nci elemanın son 31 baytı; 3. e = Blake2b256(f ‖ msg ‖ nonce) (71 bayt).
	const __global ulong *p = ak_elem(i, shift, AK_TABLE_ARGS);
	const ulong f0 = p[0], f1 = p[1], f2 = p[2], f3 = p[3];
	m[0] = (f0 >> 8) | (f1 << 56);
	m[1] = (f1 >> 8) | (f2 << 56);
	m[2] = (f2 >> 8) | (f3 << 56);
	m[3] = (f3 >> 8) | (s0 << 56);
	m[4] = (s0 >> 8) | (s1 << 56);
	m[5] = (s1 >> 8) | (s2 << 56);
	m[6] = (s2 >> 8) | (s3 << 56);
	m[7] = (s3 >> 8) | (s4 << 56);
	m[8] = s4 >> 8;
	for (k = 9; k < 16; k++) m[k] = 0UL;
	b2b_init(h);
	b2b_compress(h, m, 71UL, ~0UL);

	// ext = e ‖ e[0:3]; idx_j = (ext[j:j+4], büyük-endian) mod N. b[] e'nin büyük-endian
	// sözcükleridir; b[4] = b[0] sarmayı verir.
	ulong b[5];
	b[0] = bswap64(h[0]);
	b[1] = bswap64(h[1]);
	b[2] = bswap64(h[2]);
	b[3] = bswap64(h[3]);
	b[4] = b[0];

	// 4. k = 32 eleman 256 bitlik tamsayı olarak toplanır (mod alınmaz; 32 · 2^248 taşmaz). Her
	// sözcüğün sekiz indeksi sabit kaydırmalarla açılır ve eleman tek 32 baytlık okumayla alınır:
	// ölçülen kartta indeks başına değişken kaydırmadan ve dört ayrı 8 baytlık okumadan hızlıdır
	// (docs/MAINNET-ONCESI.md madde 7). ulong4'ün 32 baytlık hizasını arabelleğin başı ve elemanın
	// boyu sağlar.
	ulong a0 = 0UL, a1 = 0UL, a2 = 0UL, a3 = 0UL;
	for (int w = 0; w < 4; w++) {
		const ulong u = b[w], z = b[w + 1];
		uint x[8];
		x[0] = (uint)(u >> 32);
		x[1] = (uint)(u >> 24);
		x[2] = (uint)(u >> 16);
		x[3] = (uint)(u >> 8);
		x[4] = (uint)u;
		x[5] = (uint)((u << 8) | (z >> 56));
		x[6] = (uint)((u << 16) | (z >> 48));
		x[7] = (uint)((u << 24) | (z >> 40));
		for (int j = 0; j < 8; j++) {
			const ulong4 q = *(const __global ulong4 *)ak_elem(x[j] % n, shift, AK_TABLE_ARGS);
			const ulong e0 = bswap64(q.s3);
			const ulong e1 = bswap64(q.s2);
			const ulong e2 = bswap64(q.s1);
			const ulong e3 = bswap64(q.s0) & 0x00ffffffffffffffUL;
			ulong c, s;
			a0 += e0;
			c = (ulong)(a0 < e0);
			s = a1 + e1;
			a1 = s + c;
			c = (ulong)(s < e1) | (ulong)(a1 < s);
			s = a2 + e2;
			a2 = s + c;
			c = (ulong)(s < e2) | (ulong)(a2 < s);
			a3 += e3 + c;
		}
	}

	// 5. İsabet = Blake2b256(toplam, 32 bayt büyük-endian).
	m[0] = bswap64(a3);
	m[1] = bswap64(a2);
	m[2] = bswap64(a1);
	m[3] = bswap64(a0);
	for (k = 4; k < 16; k++) m[k] = 0UL;
	b2b_init(h);
	b2b_compress(h, m, 32UL, ~0UL);
	hit[0] = h[0];
	hit[1] = h[1];
	hit[2] = h[2];
	hit[3] = h[3];
}

__kernel void build(__global ulong *table, __global const ulong *mw, const uint hle, const uint base)
{
	const size_t gid = get_global_id(0);
	const uint j = base + (uint)gid;
	ulong h[8];
	ulong m[16];
	int k;

	// İlk blok: indeks (4 bayt, büyük-endian) ‖ h (4) ‖ M[0:120].
	m[0] = (ulong)bswap32(j) | ((ulong)hle << 32);
	for (k = 1; k < 16; k++) m[k] = mw[k - 1];
	b2b_init(h);
	b2b_compress(h, m, 128UL, 0UL);
	// 1..63. bloklar M'nin sonraki 128'er baytıdır.
	for (uint blk = 1u; blk < 64u; blk++) {
		for (k = 0; k < 16; k++) m[k] = mw[16u * blk - 1u + (uint)k];
		b2b_compress(h, m, 128UL * (ulong)(blk + 1u), 0UL);
	}
	// Son blok: M'nin son 8 baytı; toplam 8200 bayt.
	m[0] = mw[1023];
	for (k = 1; k < 16; k++) m[k] = 0UL;
	b2b_compress(h, m, 8200UL, ~0UL);

	const size_t o = 4u * gid;
	table[o] = h[0];
	table[o + 1u] = h[1];
	table[o + 2u] = h[2];
	table[o + 3u] = h[3];
}

__kernel void scan(AK_TABLES, __global const ulong *job, const uint n, const uint shift,
	const uint hi, const uint lo, volatile __global uint *out)
{
	const ulong nonce = (((ulong)hi << 32) | (ulong)lo) + (ulong)get_global_id(0);
	ulong hit[4];
	ak_hit(nonce, job, n, shift, AK_TABLE_ARGS, hit);

	// Büyük-endian 256 bitlik karşılaştırma: isabet <= hedef.
	const ulong x0 = bswap64(hit[0]), x1 = bswap64(hit[1]), x2 = bswap64(hit[2]), x3 = bswap64(hit[3]);
	const ulong g0 = job[4], g1 = job[5], g2 = job[6], g3 = job[7];
	if ((x0 < g0 || (x0 == g0 && (x1 < g1 || (x1 == g1 && (x2 < g2 || (x2 == g2 && x3 <= g3))))))
		&& atomic_cmpxchg(&out[0], 0u, 1u) == 0u) {
		out[1] = (uint)(nonce >> 32);
		out[2] = (uint)nonce;
		out[3] = (uint)(x0 >> 32);
		out[4] = (uint)x0;
		out[5] = (uint)(x1 >> 32);
		out[6] = (uint)x1;
		out[7] = (uint)(x2 >> 32);
		out[8] = (uint)x2;
		out[9] = (uint)(x3 >> 32);
		out[10] = (uint)x3;
	}
}

__kernel void hits(AK_TABLES, __global const ulong *job, const uint n, const uint shift,
	const uint hi, const uint lo, __global ulong *res)
{
	const size_t gid = get_global_id(0);
	const ulong nonce = (((ulong)hi << 32) | (ulong)lo) + (ulong)gid;
	ulong hit[4];
	ak_hit(nonce, job, n, shift, AK_TABLE_ARGS, hit);
	res[4u * gid] = hit[0];
	res[4u * gid + 1u] = hit[1];
	res[4u * gid + 2u] = hit[2];
	res[4u * gid + 3u] = hit[3];
}

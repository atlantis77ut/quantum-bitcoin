package core

import (
	"errors"
	"math"
	"testing"
)

func TestParseAmount(t *testing.T) {
	good := []struct {
		in   string
		want int64
	}{
		{"0", 0},
		{"0.0", 0},
		{"0.00000000", 0},
		{"1", Coin},
		{"1.5", Coin + Coin/2},
		{"1.50", Coin + Coin/2},
		{"0.1", Coin / 10},
		{"0.00000001", 1},
		{"12.34000000", 12*Coin + 34*Coin/100},
		{"21000000", 21_000_000 * Coin},
		{"92233720368", 92233720368 * Coin},
		{"92233720368.54775807", math.MaxInt64},
	}
	for _, c := range good {
		got, err := ParseAmount(c.in)
		if err != nil || got != c.want {
			t.Errorf("ParseAmount(%q) = %d, %v; beklenen %d", c.in, got, err, c.want)
		}
	}

	bad := []string{
		"", ".", "1.", ".5", "+1", "-1", "-0", "1e3", "1E3", "1,5", "1.5,0", "1 ", " 1", "1 000", "1_000",
		"0x10", "01", "00", "00.5", "1.000000001", "1.2.3", "1..2", "abc", "NaN", "Inf", "١", "1.５", "1\n",
		"92233720368.54775808", // MaxInt64 + 1
		"92233720369",          // tamsayı kısmı tek başına taşar
		"99999999999999999999999999",
	}
	for _, s := range bad {
		got, err := ParseAmount(s)
		if !errors.Is(err, ErrBadAmountText) || got != 0 {
			t.Errorf("ParseAmount(%q) = %d, %v; ret bekleniyordu", s, got, err)
		}
	}
}

// Negatif olmayan her tutar FormatAmount ile yazılıp ParseAmount ile aynı değere döner; negatif
// tutarın yazımı reddedilir.
func TestParseAmountRoundTrip(t *testing.T) {
	for _, v := range []int64{0, 1, 999, MempoolMinFee, Coin - 1, Coin, Coin + 1, 5 * Coin, 21_000_000 * Coin, math.MaxInt64 - 1, math.MaxInt64} {
		got, err := ParseAmount(FormatAmount(v))
		if err != nil || got != v {
			t.Errorf("%d -> %q -> %d, %v", v, FormatAmount(v), got, err)
		}
	}
	for _, v := range []int64{-1, -Coin, math.MinInt64} {
		if _, err := ParseAmount(FormatAmount(v)); !errors.Is(err, ErrBadAmountText) {
			t.Errorf("negatif tutar %q kabul edildi: %v", FormatAmount(v), err)
		}
	}
}

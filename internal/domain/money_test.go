package domain

import "testing"

func TestMoneyFormat(t *testing.T) {
	for _, tc := range []struct {
		m    Money
		c    Currency
		want string
	}{
		{123456, CurrencyUSD, "1234.56"},
		{123456, CurrencyJPY, "123456"},
		{5, CurrencyUSD, "0.05"},
		{0, CurrencyUSD, "0.00"},
		{-123456, CurrencyEUR, "-1234.56"},
		{99, CurrencyINR, "0.99"},
	} {
		if got := tc.m.Format(tc.c); got != tc.want {
			t.Errorf("Money(%d).Format(%s) = %q, want %q", int64(tc.m), tc.c, got, tc.want)
		}
	}
}

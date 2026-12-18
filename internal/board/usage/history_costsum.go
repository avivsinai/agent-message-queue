package usage

import (
	"math"
	"math/big"
	"math/bits"
)

const (
	// historyCostFracBits places the fixed grid at 2^-128 dollars.
	historyCostFracBits = 128
	// historyCostMaxBits bounds one row in the fixed grid to below 2^100
	// dollars. Every list-priced row fits: five int64 token classes of at most
	// 2^63 tokens each, at most maxRate (10^6) dollars per 10^6 tokens, cost
	// at most 5 * 2^63 * 1 < 2^66 dollars. Larger finite values, such as
	// recorded provider costs, add exactly through the wide sum.
	historyCostMaxBits = historyCostFracBits + 100
	// historyCostFlushRows bounds the rows summed in the fixed grid between
	// flushes: 2^27 rows below 2^228 each stay below the sign bit 2^255.
	historyCostFlushRows = 1 << 27
	// historyCostExactPrec holds any sum of float64 values exactly: the
	// float64 range spans 2^-1074 to 2^1024, plus headroom for the count.
	historyCostExactPrec = 2300
)

// historyCostSum adds costs exactly. Its total is the exact sum rounded once
// to float64, so it depends only on the multiset of added costs, never on
// their order: a bucket that collects its rows in a different order still
// encodes the same bytes. Most costs add into a fixed 256-bit grid; a cost
// outside that grid adds into an exact arbitrary-precision sum.
type historyCostSum struct {
	words [4]uint64 // two's complement of the grid sum times 2^historyCostFracBits
	rows  int
	wide  *big.Float
	// special collects NaN and infinite inputs; their sum does not depend on
	// order either.
	special    float64
	hasSpecial bool
}

func (s *historyCostSum) add(v float64) {
	if v == 0 {
		return
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		s.special, s.hasSpecial = s.special+v, true
		return
	}
	frac, exp := math.Frexp(math.Abs(v))
	mantissa := uint64(math.Ldexp(frac, 53))
	shift := exp - 53 + historyCostFracBits
	if shift < 0 {
		// Bits below the grid: shift right only when no set bit is lost.
		if shift <= -64 || mantissa&(uint64(1)<<uint(-shift)-1) != 0 {
			s.addWide(v)
			return
		}
		mantissa >>= uint(-shift)
		shift = 0
	}
	if shift+53 > historyCostMaxBits {
		s.addWide(v)
		return
	}
	if s.rows == historyCostFlushRows {
		s.flush()
	}
	s.rows++
	var magnitude [4]uint64
	word, offset := shift/64, uint(shift%64)
	magnitude[word] = mantissa << offset
	if offset != 0 && word+1 < len(magnitude) {
		magnitude[word+1] = mantissa >> (64 - offset)
	}
	var carry uint64
	for i := range s.words {
		if v > 0 {
			s.words[i], carry = bits.Add64(s.words[i], magnitude[i], carry)
		} else {
			s.words[i], carry = bits.Sub64(s.words[i], magnitude[i], carry)
		}
	}
}

func (s *historyCostSum) addWide(v float64) {
	if s.wide == nil {
		s.wide = new(big.Float).SetPrec(historyCostExactPrec)
	}
	s.wide.Add(s.wide, new(big.Float).SetFloat64(v))
}

// grid returns the exact value of the fixed-grid sum.
func (s *historyCostSum) grid() *big.Float {
	words := s.words
	negative := words[3]>>63 == 1
	if negative {
		carry := uint64(1)
		for i := range words {
			words[i], carry = bits.Add64(^words[i], 0, carry)
		}
	}
	x := new(big.Int)
	for i := len(words) - 1; i >= 0; i-- {
		x.Lsh(x, 64).Or(x, new(big.Int).SetUint64(words[i]))
	}
	if negative {
		x.Neg(x)
	}
	sum := new(big.Float).SetInt(x)
	return sum.SetMantExp(sum, -historyCostFracBits)
}

func (s *historyCostSum) flush() {
	if s.wide == nil {
		s.wide = new(big.Float).SetPrec(historyCostExactPrec)
	}
	s.wide.Add(s.wide, s.grid())
	s.words, s.rows = [4]uint64{}, 0
}

// total rounds the exact sum to the nearest float64.
func (s *historyCostSum) total() float64 {
	sum := s.grid()
	if s.wide != nil {
		sum = new(big.Float).SetPrec(historyCostExactPrec).Add(s.wide, sum)
	}
	value, _ := sum.Float64()
	if s.hasSpecial {
		return s.special + value
	}
	return value
}

package usage

import (
	"math"
	"math/big"
	"math/bits"
)

const (
	// historyCostFracBits places the grid at 2^-160 dollars, far below any
	// priced token; finer parts of a row's cost are truncated toward zero.
	historyCostFracBits = 160
	// historyCostMaxBits bounds one row's grid magnitude to 2^32 dollars, so
	// the 256-bit sum of up to 2^62 rows cannot reach its sign bit.
	historyCostMaxBits = historyCostFracBits + 32
)

// historyCostSum adds costs exactly on a fixed binary grid. Its total depends
// only on the multiset of added costs, never on their order, so a bucket that
// collects its rows in a different order still encodes the same bytes.
type historyCostSum struct {
	words [4]uint64 // two's complement of the sum times 2^historyCostFracBits
	// special collects NaN, infinities, and rows at or above 2^32 dollars as
	// infinities; these sums do not depend on order either.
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
	if shift+53 > historyCostMaxBits {
		s.special, s.hasSpecial = s.special+math.Copysign(math.Inf(1), v), true
		return
	}
	if shift < 0 {
		if shift <= -64 {
			return
		}
		mantissa >>= uint(-shift)
		shift = 0
	}
	var magnitude [4]uint64
	word, offset := shift/64, uint(shift%64)
	magnitude[word] = mantissa << offset
	if offset != 0 {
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

// total rounds the exact sum to the nearest float64.
func (s *historyCostSum) total() float64 {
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
	sum := new(big.Float).SetInt(x)
	value, _ := sum.SetMantExp(sum, -historyCostFracBits).Float64()
	if negative {
		value = -value
	}
	if s.hasSpecial {
		return s.special + value
	}
	return value
}

package releases

import (
	"hash/fnv"
	"math"
	"math/bits"
)

// sketch is a HyperLogLog with 2^8 one-byte registers (about 6.5 % standard error), stored as a 256-byte
// BLOB; empty (nil) means no users. Merging two sketches takes the larger value per register, so the
// distinct count over several hours is the estimate of the merged sketch.
type sketch []byte

const (
	hllBits      = 8
	hllRegisters = 1 << hllBits
)

func hashID(id string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(id))
	x := h.Sum64()
	// splitmix64 finaliser: FNV's high bits are weak for short, similar ids.
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}

func (s *sketch) add(id string) {
	if id == "" {
		return
	}
	if len(*s) != hllRegisters {
		*s = make(sketch, hllRegisters)
	}
	h := hashID(id)
	idx := h >> (64 - hllBits)
	rank := byte(bits.LeadingZeros64(h<<hllBits|1<<(hllBits-1)) + 1)
	if rank > (*s)[idx] {
		(*s)[idx] = rank
	}
}

func (s *sketch) merge(o []byte) {
	if len(o) != hllRegisters {
		return
	}
	if len(*s) != hllRegisters {
		*s = make(sketch, hllRegisters)
	}
	for i, v := range o {
		if v > (*s)[i] {
			(*s)[i] = v
		}
	}
}

// estimate is the distinct count (linear counting for small sets, as in the HyperLogLog paper).
func (s sketch) estimate() int64 {
	if len(s) != hllRegisters {
		return 0
	}
	m := float64(hllRegisters)
	var sum float64
	zeros := 0
	for _, v := range s {
		sum += math.Ldexp(1, -int(v))
		if v == 0 {
			zeros++
		}
	}
	alpha := 0.7213 / (1 + 1.079/m)
	e := alpha * m * m / sum
	if e <= 2.5*m && zeros > 0 {
		e = m * math.Log(m/float64(zeros))
	}
	return int64(math.Round(e))
}

package usage

import (
	"os"
	"strings"
)

// transcript is what one read took from one session file. start is where the
// read began: a file longer than the window is not read from its first line.
type transcript[F any] struct {
	inProject bool
	start     int64
	facts     F
}

func loadTranscript[F any](open func() (*os.File, error), read func(*os.File) transcript[F]) transcript[F] {
	f, err := open()
	if err != nil {
		return transcript[F]{}
	}
	defer func() { _ = f.Close() }()
	return read(f)
}

const maxInternStrings = 256

// shrinkSlice copies live elements into a right-sized backing array when a
// slice holds meaningful unused capacity. Unlike slices.Clip, it releases the
// oversized backing array for GC.
func shrinkSlice[T any](s []T) []T {
	if len(s) == 0 {
		return nil
	}
	if cap(s)-len(s) < 16 || cap(s) <= len(s)+len(s)/8 {
		return s
	}
	out := make([]T, len(s))
	copy(out, s)
	return out
}

// stringInterner deduplicates repeated low-cardinality strings (model, session
// id, provider, account keys) within a single transcript read. It is capped so
// unexpected high-cardinality values never grow unbounded, and is discarded
// once the file read completes.
type stringInterner map[string]string

func (in *stringInterner) intern(s string) string {
	if s == "" {
		return ""
	}
	if *in == nil {
		*in = make(map[string]string, 16)
	}
	if existing, ok := (*in)[s]; ok {
		return existing
	}
	if len(*in) >= maxInternStrings {
		return s
	}
	cloned := strings.Clone(s)
	(*in)[cloned] = cloned
	return cloned
}

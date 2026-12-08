package httpx

import (
	"strconv"
	"strings"
)

// ParseByteRange resolves one HTTP byte range against the representation size.
func ParseByteRange(header string, size int64) (start, length int64, ok bool) {
	if size < 0 || !strings.HasPrefix(header, "bytes=") || strings.Contains(header, ",") {
		return 0, 0, false
	}
	spec := strings.TrimPrefix(header, "bytes=")
	lo, hi, found := strings.Cut(spec, "-")
	if !found || lo == "" && hi == "" {
		return 0, 0, false
	}
	if lo == "" {
		suffix, err := strconv.ParseInt(hi, 10, 64)
		if err != nil || suffix <= 0 {
			return 0, 0, false
		}
		if size == 0 {
			return 0, 0, false
		}
		if suffix > size {
			suffix = size
		}
		return size - suffix, suffix, true
	}
	start, err := strconv.ParseInt(lo, 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, 0, false
	}
	if hi == "" {
		return start, size - start, true
	}
	end, err := strconv.ParseInt(hi, 10, 64)
	if err != nil || end < start {
		return 0, 0, false
	}
	if end >= size {
		end = size - 1
	}
	return start, end - start + 1, true
}

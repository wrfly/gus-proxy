package utils

import (
	"crypto/md5"
	"fmt"
	"sort"
	"strings"
)

// HashSlice returns a deterministic order-independent MD5 digest of slice
// without mutating the input slice.
func HashSlice(slice []string) string {
	cp := make([]string, len(slice))
	copy(cp, slice)
	sort.Strings(cp)
	sum := md5.Sum([]byte(strings.Join(cp, "\x00")))
	return fmt.Sprintf("%x", sum)
}

package publisher

import (
	"cmp"
	"errors"
	"strconv"
	"strings"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/xpi"
)

// versionKey represents the one-to-four numeric components accepted by the
// XPI validator. Firefox compares missing trailing components as zero.
type versionKey [4]uint32

func parseVersion(value string) (versionKey, error) {
	var key versionKey
	if !xpi.ValidVersion(value) {
		return key, errors.New("invalid Firefox extension version")
	}
	for i, part := range strings.Split(value, ".") {
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return key, errors.New("invalid Firefox extension version")
		}
		key[i] = uint32(n)
	}
	return key, nil
}

func compareVersion(a, b versionKey) int {
	for i := range a {
		if order := cmp.Compare(a[i], b[i]); order != 0 {
			return order
		}
	}
	return 0
}

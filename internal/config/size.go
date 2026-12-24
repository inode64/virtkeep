package config

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

var errSize = errors.New("invalid size, use a number of bytes or a unit such as 4MiB or 1GiB")

// units goes from the largest one to the smallest one.
//
//nolint:gochecknoglobals // It is a constant table.
var units = []struct {
	name  string
	shift uint
}{{"TiB", 40}, {"GiB", 30}, {"MiB", 20}, {"KiB", 10}}

// Size is a number of bytes.
type Size uint64

// UnmarshalText reads a number with an optional binary unit.
func (s *Size) UnmarshalText(text []byte) error {
	number, shift := string(text), uint(0)

	for _, unit := range units {
		if value, found := strings.CutSuffix(number, unit.name); found {
			number, shift = strings.TrimSpace(value), unit.shift

			break
		}
	}

	value, err := strconv.ParseUint(number, 10, 64)
	if err != nil || value > math.MaxUint64>>shift {
		return fmt.Errorf("%w: %q", errSize, text)
	}

	*s = Size(value << shift)

	return nil
}

// MarshalText writes the size with the largest exact unit.
func (s Size) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

func (s Size) String() string {
	for _, unit := range units {
		if s != 0 && s%(1<<unit.shift) == 0 {
			return strconv.FormatUint(uint64(s>>unit.shift), 10) + unit.name
		}
	}

	return strconv.FormatUint(uint64(s), 10)
}

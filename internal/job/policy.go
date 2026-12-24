package job

import (
	"errors"
	"fmt"
	"slices"
)

var errPolicy = errors.New("unknown value")

// choose sets a policy to one of its values.
func choose[Policy ~string](policy *Policy, text []byte, values ...Policy) error {
	if !slices.Contains(values, Policy(text)) {
		return fmt.Errorf("%w %q, use one of %q", errPolicy, text, values)
	}

	*policy = Policy(text)

	return nil
}

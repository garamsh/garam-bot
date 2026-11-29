package reader_test

import (
	"testing"

	"github.com/garamsh/garam-bot/api/declaration/v1alpha1/conformance/reader"
)

// The reference reader passes the reader suite: it is the suite's own control.
func TestReferenceReader(t *testing.T) {
	reader.Run(t, reader.ReferenceReader{}.Readers())
}

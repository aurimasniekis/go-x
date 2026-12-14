package s3test_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/s3"
	"github.com/aurimasniekis/go-x/s3/s3test"
)

func TestRun(t *testing.T) {
	t.Parallel()
	for _, pathStyle := range []bool{true, false} {
		name := "virtual-hosted"
		if pathStyle {
			name = "path-style"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := s3test.New(t, "AKIATEST")
			s3test.Run(t, func(t *testing.T) *s3.Client {
				t.Helper()
				return srv.Client(t, "bucket-one", pathStyle)
			})
		})
	}
}

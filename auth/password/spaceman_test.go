package password_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/auth/password"
)

// Hashes written by go-spaceman's internal/auth HashPassword (commit
// f597e3b) with throwaway passwords. Its production parameter set is
// version 1; its tests also run with version 2. Calibrate there can raise
// the number of passes, which the third vector stands for.
const (
	spacemanV1 = "$argon2id$v=19$m=65536,t=3,p=2$RKCs6xBGvEy/+H/pm9Pypw$rAyy0aH1AmXE50u43YdoRXLV6X8AJPNPfRAo7lZO2Ss"
	spacemanV2 = "$argon2id$v=19$m=8192,t=1,p=1$6JXgfVi9u0mzIoYd3mkZEw$k78AoS/KhMjfLAT5pGImJtZQCFPtYNc6upLSzE7w8RM"
	spacemanT5 = "$argon2id$v=19$m=65536,t=5,p=2$02XBS24CB0WPmMdpEe7T/A$mYynVXYkxs6g/Nr106OYVDA38Dh4qnmbpnaOoqlIYzw"
)

// TestVerifyGoSpacemanHashes checks that hashes already stored by
// go-spaceman verify, and that needsRehash is reported against the
// Hasher's own parameters.
func TestVerifyGoSpacemanHashes(t *testing.T) {
	t.Parallel()
	v1 := password.Params{Memory: 64 * 1024, Time: 3, Threads: 2, KeyLen: 32, SaltLen: 16}
	v2 := password.Params{Memory: 8 * 1024, Time: 1, Threads: 1, KeyLen: 32, SaltLen: 16}
	tests := []struct {
		name       string
		phc        string
		plain      string
		hasher     password.Params
		wantRehash bool
	}{
		{name: "v1 with v1 hasher", phc: spacemanV1, plain: "correct horse battery staple", hasher: v1},
		{name: "v1 with default hasher", phc: spacemanV1, plain: "correct horse battery staple", hasher: password.DefaultParams()},
		{name: "v1 with v2 hasher", phc: spacemanV1, plain: "correct horse battery staple", hasher: v2, wantRehash: true},
		{name: "v1 with low-memory hasher", phc: spacemanV1, plain: "correct horse battery staple", hasher: password.OWASPMinimumParams(), wantRehash: true},
		{name: "v2 with v2 hasher", phc: spacemanV2, plain: "pässwörd-v2-lowmem", hasher: v2},
		{name: "v2 with v1 hasher", phc: spacemanV2, plain: "pässwörd-v2-lowmem", hasher: v1, wantRehash: true},
		{name: "decomposed password normalizes", phc: spacemanV2, plain: "pa\xcc\x88sswo\xcc\x88rd-v2-lowmem", hasher: v2},
		{name: "calibrated passes with v1 hasher", phc: spacemanT5, plain: "another throwaway pw 12345", hasher: v1, wantRehash: true},
		{name: "calibrated passes with matching hasher", phc: spacemanT5, plain: "another throwaway pw 12345", hasher: password.Params{Memory: 64 * 1024, Time: 5, Threads: 2, KeyLen: 32, SaltLen: 16}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, err := password.New(password.WithParams(tt.hasher))
			if err != nil {
				t.Fatal(err)
			}
			ok, rehash, err := h.Verify(t.Context(), tt.phc, tt.plain)
			if err != nil || !ok || rehash != tt.wantRehash {
				t.Errorf("Verify = %v, %v, %v; want true, %v, nil", ok, rehash, err, tt.wantRehash)
			}
			ok, rehash, err = h.Verify(t.Context(), tt.phc, tt.plain+"x")
			if err != nil || ok || rehash {
				t.Errorf("Verify(wrong password) = %v, %v, %v; want false, false, nil", ok, rehash, err)
			}
		})
	}
}

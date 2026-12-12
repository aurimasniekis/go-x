package otp_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/auth/otp"
)

func TestEncodeSecret(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		secret []byte
		want   string
	}{
		{name: "empty", secret: nil, want: ""},
		{name: "classic", secret: []byte("Hello!\xde\xad\xbe\xef"), want: "JBSWY3DPEHPK3PXP"},
		{name: "rfc seed", secret: []byte(rfcSecret), want: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"},
		{name: "no padding", secret: []byte("a"), want: "ME"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := otp.EncodeSecret(tt.secret); got != tt.want {
				t.Errorf("EncodeSecret = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDecodeSecret(t *testing.T) {
	t.Parallel()

	classic := []byte("Hello!\xde\xad\xbe\xef")
	tests := []struct {
		name    string
		in      string
		want    []byte
		wantErr bool
	}{
		{name: "canonical", in: "JBSWY3DPEHPK3PXP", want: classic},
		{name: "lower case", in: "jbswy3dpehpk3pxp", want: classic},
		{name: "groups with spaces", in: "JBSW Y3DP EHPK 3PXP", want: classic},
		{name: "groups with hyphens", in: "jbsw-y3dp-ehpk-3pxp", want: classic},
		{name: "tabs and surrounding space", in: "\tJBSWY3DP EHPK3PXP ", want: classic},
		{name: "padding", in: "ME======", want: []byte("a")},
		{name: "no padding", in: "ME", want: []byte("a")},
		{name: "empty", in: "", wantErr: true},
		{name: "only separators", in: " - = ", wantErr: true},
		{name: "invalid character", in: "JBSWY3DPEHPK3PX1", wantErr: true},
		{name: "invalid length", in: "JBSWY3DPE", wantErr: true},
		{name: "inner padding", in: "ME==ME", wantErr: true},
		{name: "inner padding full group", in: "ME==MEAA", wantErr: true},
		{name: "line break", in: "JBSWY3DP\nEHPK3PXP", wantErr: true},
		{name: "only line breaks", in: "2\r", wantErr: true},
		{name: "nonzero trailing bits", in: "MF", wantErr: true},
		{name: "nonzero trailing bits long", in: "JBSWY3DPEB", wantErr: true},
		{name: "truncated group", in: "JBSWY3DPEHP", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := otp.DecodeSecret(tt.in)
			if tt.wantErr {
				if !errors.Is(err, otp.ErrInvalidSecret) {
					t.Fatalf("err = %v, want ErrInvalidSecret", err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if !bytes.Equal(got, tt.want) {
				t.Errorf("DecodeSecret = %x, want %x", got, tt.want)
			}
		})
	}
}

func TestDecodeSecretErrorHidesInput(t *testing.T) {
	t.Parallel()

	const in = "SECRETSECRET1"

	_, err := otp.DecodeSecret(in)
	if err == nil {
		t.Fatal("no error")
	}

	if bytes.Contains([]byte(err.Error()), []byte("SECRET")) {
		t.Errorf("error %q contains the input", err)
	}
}

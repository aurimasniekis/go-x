package sealstream_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sealstream"
)

// Seal a stream and open it again. The wrapper holds the key-encryption
// key; here a random one, in a program it comes from keyring.LoadKEK.
func Example() {
	ctx := context.Background()
	w, _ := keyring.NewLocalWrapper(keyring.GenerateKEK())
	h := sealstream.Header{Kind: "file:db/main.sqlite", ID: "bkp_01"}

	var sealed bytes.Buffer
	if err := sealstream.Seal(ctx, &sealed, strings.NewReader("backup contents"), w, h); err != nil {
		fmt.Println("seal:", err)
		return
	}

	r, info, err := sealstream.Open(ctx, &sealed, w, h)
	if err != nil {
		fmt.Println("open:", err)
		return
	}
	plain, err := io.ReadAll(r) // read to the end: that is where truncation shows
	fmt.Printf("%s %s %q %v\n", info.Kind, info.ID, plain, err)
	// Output: file:db/main.sqlite bkp_01 "backup contents" <nil>
}

// A stream cut short is an error, not a shorter stream.
func ExampleOpen_truncated() {
	ctx := context.Background()
	w, _ := keyring.NewLocalWrapper(keyring.GenerateKEK())
	h := sealstream.Header{Kind: "manifest", ID: "bkp_01"}

	var sealed bytes.Buffer
	_ = sealstream.Seal(ctx, &sealed, strings.NewReader("data"), w, h)
	cut := sealed.Bytes()[:sealed.Len()-3]

	r, _, err := sealstream.Open(ctx, bytes.NewReader(cut), w, h)
	if err != nil {
		fmt.Println(err)
		return
	}
	_, err = io.ReadAll(r)
	fmt.Println(errors.Is(err, sealstream.ErrTruncated), errors.Is(err, sealstream.ErrInvalid))
	// Output: true true
}

// A stream opens only where it was sealed for: another ID is refused.
func ExampleOpen_wrongPlace() {
	ctx := context.Background()
	w, _ := keyring.NewLocalWrapper(keyring.GenerateKEK())

	var sealed bytes.Buffer
	_ = sealstream.Seal(ctx, &sealed, strings.NewReader("data"), w, sealstream.Header{Kind: "manifest", ID: "bkp_01"})

	_, _, err := sealstream.Open(ctx, &sealed, w, sealstream.Header{Kind: "manifest", ID: "bkp_02"})
	fmt.Println(errors.Is(err, sealstream.ErrInvalid))
	// Output: true
}

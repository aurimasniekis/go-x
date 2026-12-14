package sshkey_test

import (
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/sshkey"
)

// Generate an Ed25519 key for a deploy key: keep PrivatePEM secret, give
// Authorized to the git host, and show Fingerprint to the person who
// approves it.
func ExampleGenerate() {
	pair, err := sshkey.Generate("deploy@example")
	if err != nil {
		panic(err)
	}
	fmt.Println(strings.HasPrefix(string(pair.PrivatePEM), "-----BEGIN OPENSSH PRIVATE KEY-----"))
	fmt.Println(strings.HasPrefix(pair.Authorized, "ssh-ed25519 "), strings.HasSuffix(pair.Authorized, " deploy@example"))
	fmt.Println(strings.HasPrefix(pair.Fingerprint, "SHA256:"))
	// Output:
	// true
	// true true
	// true
}

// Fingerprint identifies an authorized_keys line the way ssh-keygen -l does.
func ExampleFingerprint() {
	pair, _ := sshkey.Generate("")
	fp, err := sshkey.Fingerprint(pair.Authorized)
	fmt.Println(fp == pair.Fingerprint, err)

	_, err = sshkey.Fingerprint("not a key")
	fmt.Println(err != nil)
	// Output:
	// true <nil>
	// true
}

// ParseKnownHosts validates untrusted known_hosts text, such as a pinned
// host key a user pasted, before it is stored or used. The zero Limits allow
// 32 entries and 16 KiB.
func ExampleParseKnownHosts() {
	pair, _ := sshkey.Generate("")
	text := "# pinned\ngit.example.com " + pair.Authorized + "\n"

	keys, err := sshkey.ParseKnownHosts(text, sshkey.Limits{})
	fmt.Println(len(keys), keys[0].Hosts, err)

	_, err = sshkey.ParseKnownHosts(text, sshkey.Limits{MaxBytes: 8})
	fmt.Println(err)
	// Output:
	// 1 [git.example.com] <nil>
	// sshkey: known_hosts over limit: longer than 8 bytes
}

// KnownHostLine pins a host key for an address; a non-standard port is
// written in brackets.
func ExampleKnownHostLine() {
	pair, _ := sshkey.Generate("")
	_ = pair
	// The key comes from the server in practice; here a generated one.
	keys, _ := sshkey.ParseKnownHosts("h "+pair.Authorized, sshkey.Limits{})
	line := sshkey.KnownHostLine("127.0.0.1:2222", keys[0].Key)
	fmt.Println(strings.HasPrefix(line, "[127.0.0.1]:2222 ssh-ed25519 "))
	// Output: true
}

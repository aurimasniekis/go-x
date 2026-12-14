package sshtest_test

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/aurimasniekis/go-x/sshkey"
	"github.com/aurimasniekis/go-x/sshkey/sshtest"
)

// exampleT lets an Example run the helpers that need a testing.TB.
type exampleT struct {
	testing.TB
	cleanups []func()
}

func (e *exampleT) Helper()                   {}
func (e *exampleT) Cleanup(f func())          { e.cleanups = append(e.cleanups, f) }
func (e *exampleT) Context() context.Context  { return context.Background() }
func (e *exampleT) Fatal(args ...any)         { panic(fmt.Sprint(args...)) }
func (e *exampleT) Fatalf(f string, a ...any) { panic(fmt.Sprintf(f, a...)) }

// Start a git host that accepts one key, then connect to it. In a test,
// pass the *testing.T; the host stops at test cleanup. Point git at it with
// ssh://git@ADDR/<path to a repository> and the known_hosts line returned
// here (see the agentsock package for a ready GIT_SSH_COMMAND).
func ExampleGitServer() {
	t := &exampleT{}
	defer func() {
		for _, f := range t.cleanups {
			f()
		}
	}()
	_, signer := sshtest.NewKey(t)
	addr, knownHost := sshtest.GitServer(t, func(k ssh.PublicKey) bool {
		return bytes.Equal(k.Marshal(), signer.PublicKey().Marshal())
	}, sshtest.AllowPush())

	hosts, err := sshkey.ParseKnownHosts(knownHost, sshkey.Limits{})
	if err != nil {
		panic(err)
	}
	client, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:            "git",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.FixedHostKey(hosts[0].Key),
	})
	if err != nil {
		panic(err)
	}
	defer func() { _ = client.Close() }()
	fmt.Println("connected")
	// Output: connected
}

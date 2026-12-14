package agentsock_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/aurimasniekis/go-x/sshkey"
	"github.com/aurimasniekis/go-x/sshkey/agentsock"
)

// Serve a signer on a private socket for one git operation. The returned
// environment makes git's ssh use only that agent and the pinned host key;
// a client of the socket can list the key and have data signed, but never
// read the private key.
func ExampleServe() {
	ctx := context.Background()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostSigner, _ := ssh.NewSignerFromKey(hostPriv)

	pinned, err := sshkey.ParseKnownHosts(sshkey.KnownHostLine("git.example.com", hostSigner.PublicKey()), sshkey.Limits{})
	if err != nil {
		panic(err)
	}
	a, err := agentsock.Serve(ctx, signer, pinned)
	if err != nil {
		panic(err)
	}
	defer func() { _ = a.Close() }()

	// A git command started with its Env set to os.Environ() plus a.Env()
	// authenticates through the agent.
	env := a.Env()
	fmt.Println(env[0])
	fmt.Println(strings.Contains(env[1], "StrictHostKeyChecking=yes"))

	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", a.Socket())
	if err != nil {
		panic(err)
	}
	defer func() { _ = conn.Close() }()
	client := agent.NewClient(conn)
	keys, _ := client.List()
	fmt.Println(len(keys), "key offered")
	fmt.Println(client.RemoveAll() != nil)
	// Output:
	// GIT_SSH_VARIANT=ssh
	// true
	// 1 key offered
	// true
}

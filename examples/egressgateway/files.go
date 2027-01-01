package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// writeWorkloadFiles writes what each workload is given: how to reach the
// gateway, its own lease token and the roots it has to trust. The files are a
// snapshot: a rotation changes the bundle, not the file a client already has.
func (n *Node) writeWorkloadFiles(ctx context.Context) error {
	if n.cfg.Out == "" {
		return nil
	}
	if err := os.MkdirAll(n.cfg.Out, 0o700); err != nil {
		return fmt.Errorf("output directory: %w", err)
	}
	out, err := filepath.Abs(n.cfg.Out)
	if err != nil {
		return fmt.Errorf("output directory: %w", err)
	}
	upstreamPEM, err := certificatesPEM(n.upstream.roots)
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(out, "upstream-ca.pem"), upstreamPEM); err != nil {
		return err
	}
	for _, w := range n.workloads {
		bundle, err := n.bundle(ctx, w.tenant)
		if err != nil {
			return err
		}
		ca := filepath.Join(out, w.tenant+"-ca.pem")
		if err := writeFile(ca, bundle.PEM()); err != nil {
			return err
		}
		env := []string{
			"PROXY=" + quote("http://"+w.name+":"+w.token+"@"+n.proxyAddr),
			"CA=" + quote(ca),
			"UPSTREAM_CA=" + quote(filepath.Join(out, "upstream-ca.pem")),
			"PORT=" + strconv.Itoa(int(w.network.tlsPort)),
			"DNS_PORT=" + strconv.Itoa(int(w.network.dnsPort)),
			"PAGE=" + quote(n.pageURL),
		}
		if err := writeFile(filepath.Join(out, w.name+".env"), []byte(strings.Join(env, "\n")+"\n")); err != nil {
			return err
		}
	}
	return nil
}

// quote makes a value safe to source from a shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// writeFile replaces a file that only its owner can read.
func writeFile(path string, data []byte) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	return nil
}

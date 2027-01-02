package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// writeWorkloadFiles writes what each workload is given: how to reach the
// gateway, its own lease token and the roots it has to trust. The files are a
// snapshot: a rotation changes the bundle, not the file a client already has.
// The operator's file is apart: a workload that is told where the page is
// could approve its own requests.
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
	info, err := os.Stat(out)
	if err != nil {
		return fmt.Errorf("output directory: %w", err)
	}
	// Whoever can write the directory can replace the files in it.
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%w: %s can be written by others", errConfig, out)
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
			// In the environment, not on a command line: every local user
			// can read the process list.
			"export HTTPS_PROXY=" + quote("http://"+w.name+":"+w.token+"@"+n.proxyAddr),
			"CA=" + quote(ca),
			"UPSTREAM_CA=" + quote(filepath.Join(out, "upstream-ca.pem")),
			"PORT=" + strconv.Itoa(int(w.network.tlsPort)),
			"DNS_PORT=" + strconv.Itoa(int(w.network.dnsPort)),
			"STATUS_URL=" + quote(n.endpointURL),
			"TOKEN=" + quote(w.token),
		}
		if err := n.writeEnv(filepath.Join(out, w.name+".env"), env); err != nil {
			return err
		}
	}
	return n.writeEnv(filepath.Join(out, "operator.env"), []string{"PAGE=" + quote(n.pageURL)})
}

// writeEnv writes a file for a shell to source, which Close removes.
func (n *Node) writeEnv(path string, lines []string) error {
	n.envFiles = append(n.envFiles, path)
	return writeFile(path, []byte(strings.Join(lines, "\n")+"\n"))
}

// quote makes a value safe to source from a shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// writeFile replaces a file that only its owner can read.
func writeFile(path string, data []byte) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return createFile(path, data)
}

// createFile writes a new file that only its owner can read.
func createFile(path string, data []byte) error {
	// O_EXCL: never write through something that appeared at the path since
	// writeFile removed what was there.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	_, err = f.Write(data)
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

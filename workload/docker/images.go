package docker

import (
	"archive/tar"
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// binaryPath is the helper binary in the helper image.
const binaryPath = "/bootstrap"

// imagePath escapes a reference for the path of a request; its slashes stay.
func imagePath(ref string) (string, error) {
	if ref == "" || len(ref) > 512 || strings.ContainsAny(ref, "?#%") || strings.Contains(ref, "..") ||
		strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "-") ||
		strings.ContainsFunc(ref, func(r rune) bool { return !unicode.IsGraphic(r) || unicode.IsSpace(r) }) {
		return "", fmt.Errorf("%w: image %q", ErrInvalidLaunch, clean(ref))
	}
	parts := strings.Split(ref, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return "/images/" + strings.Join(parts, "/") + "/json", nil
}

// image returns the image of a reference, pulling it when the engine does not
// have it.
func (p *Platform) image(ctx context.Context, ref string) (imageInspect, error) {
	var img imageInspect
	path, err := imagePath(ref)
	if err != nil {
		return img, err
	}
	err = p.api.get(ctx, path, nil, &img)
	if !isStatus(err, http.StatusNotFound) {
		return img, err
	}
	// Without a tag or digest the engine would pull every tag.
	query := url.Values{"fromImage": {ref}}
	if name := ref[strings.LastIndex(ref, "/")+1:]; !strings.ContainsAny(name, ":@") {
		query.Set("tag", "latest")
	}
	// A pull leaves only an image, which is kept, so it ends with the caller.
	res, err := p.api.send(ctx, http.MethodPost, "/images/create", query, nil, "")
	if err != nil {
		return img, err
	}
	defer drain(res)
	if err := messages(res.Body, "pull "+clean(ref)); err != nil {
		return img, err
	}
	err = p.api.get(ctx, path, nil, &img)
	return img, err
}

// helperImage returns the image of the helper binary for the engine, importing
// it when it is not there. The image is named after the content and kept.
func (p *Platform) helperImage(ctx context.Context, e engine) (string, error) {
	call, cancel := context.WithTimeout(ctx, p.callTimeout)
	defer cancel()
	artifact, err := bounded(call, func() (bootstrap.Artifact, error) {
		return p.binaries.Resolve(call, bootstrap.Target{OS: "linux", Arch: e.arch})
	}, nil)
	if err != nil {
		return "", fmt.Errorf("docker: helper binary for linux/%s: %w", e.arch, err)
	}
	if artifact.Target.OS != "linux" || artifact.Target.Arch != e.arch {
		return "", fmt.Errorf("docker: helper binary: %w: %s", bootstrap.ErrTargetMismatch, artifact.Target)
	}
	sum := hex.EncodeToString(artifact.SHA256[:])
	repository, tag := p.prefix+"-helper", sum[:32]
	ref := repository + ":" + tag
	var img imageInspect
	err = p.api.get(ctx, "/images/"+ref+"/json", nil, &img)
	if err == nil && img.Config.Labels[labelBinary] == sum {
		return img.ID, nil
	}
	if err != nil && !isStatus(err, http.StatusNotFound) {
		return "", err
	}
	query := url.Values{
		"fromSrc": {"-"}, "repo": {repository}, "tag": {tag}, "platform": {"linux/" + e.arch},
		"changes": {"LABEL " + labelBinary + "=" + sum},
	}
	err = p.api.upload(ctx, http.MethodPost, "/images/create", query, func(w *tar.Writer) error {
		blob, err := artifact.Blob()
		if err != nil {
			return fmt.Errorf("docker: helper binary: %w", err)
		}
		return tarBlob(w, strings.TrimPrefix(binaryPath, "/"), 0o555, blob)
	})
	if err != nil {
		return "", fmt.Errorf("docker: import the helper image: %w", err)
	}
	if err := p.api.get(ctx, "/images/"+ref+"/json", nil, &img); err != nil {
		return "", err
	}
	return img.ID, nil
}

// tarBlob writes a blob as one file, checking its size and checksum.
func tarBlob(w *tar.Writer, name string, mode int64, blob isolation.Blob) error {
	if blob.Size < 0 || blob.Body == nil {
		return fmt.Errorf("docker: %w", isolation.ErrBlobMismatch)
	}
	if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: mode, Size: blob.Size}); err != nil {
		_ = blob.Body.Close()
		return fmt.Errorf("docker: write archive: %w", err)
	}
	if err := blob.Transfer(w); err != nil {
		return fmt.Errorf("docker: %w", err)
	}
	return nil
}

// tarFile writes a small file.
func tarFile(w *tar.Writer, name string, mode int64, content []byte) error {
	if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: mode, Size: int64(len(content))}); err != nil {
		return fmt.Errorf("docker: write archive: %w", err)
	}
	if _, err := w.Write(content); err != nil {
		return fmt.Errorf("docker: write archive: %w", err)
	}
	return nil
}

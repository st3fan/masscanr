package remote

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sync"
)

type bannerTool struct {
	name, version, digest string
	args                  []string
	mu                    sync.Mutex
	binary                []byte
}

// Digests pin the Linux x64 GitHub release archives. Workers on both providers
// use x64 images. The controller verifies and extracts each archive once.
var httpxBannerTool = bannerTool{
	name: "httpx", version: "1.12.0",
	digest: "9d8439e8b6c9aa7d1e2314817a392e00d5178da3af5652f7475f88868f418f76",
	args: []string{
		"-silent", "-json", "-disable-update-check", "-no-fallback-scheme",
		"-status-code", "-title", "-web-server", "-tech-detect",
		"-threads", "4", "-rate-limit", "8", "-timeout", "3", "-retries", "0",
		"-response-size-to-read", "32768",
	},
}

var tlsxBannerTool = bannerTool{
	name: "tlsx", version: "1.5.0",
	digest: "9458e2066d311f9d96973a6a103922fe2529ee98f1061eff464917f6f22809d4",
	args: []string{
		"-silent", "-json", "-disable-update-check", "-scan-mode", "ctls",
		"-probe-status", "-concurrency", "4", "-timeout", "3", "-retry", "1",
	},
}

func (tool *bannerTool) load(ctx context.Context) ([]byte, error) {
	tool.mu.Lock()
	defer tool.mu.Unlock()
	if tool.binary != nil {
		return tool.binary, nil
	}

	url := fmt.Sprintf("https://github.com/projectdiscovery/%s/releases/download/v%s/%s_%s_linux_amd64.zip",
		tool.name, tool.version, tool.name, tool.version)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s release download: HTTP %d", tool.name, response.StatusCode)
	}
	const maxArchive = 32 << 20
	archive, err := io.ReadAll(io.LimitReader(response.Body, maxArchive+1))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(archive)
	if len(archive) > maxArchive || hex.EncodeToString(sum[:]) != tool.digest {
		return nil, fmt.Errorf("%s release checksum mismatch", tool.name)
	}
	files, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	for _, entry := range files.File {
		if entry.Name != tool.name {
			continue
		}
		binary, err := readBannerBinary(entry)
		if err != nil {
			return nil, err
		}
		tool.binary = binary
		return binary, nil
	}
	return nil, fmt.Errorf("%s executable missing from release", tool.name)
}

func readBannerBinary(entry *zip.File) ([]byte, error) {
	const maxBinary = 96 << 20
	if entry.UncompressedSize64 == 0 || entry.UncompressedSize64 > maxBinary {
		return nil, fmt.Errorf("unexpected discovery executable size")
	}
	body, err := entry.Open()
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(io.LimitReader(body, maxBinary+1))
}

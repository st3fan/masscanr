package remote

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/st3fan/masscanr/internal/cloud"
	"github.com/st3fan/masscanr/internal/scan"
)

func (s *SSH) DiscoverBanners(ctx context.Context, worker cloud.Worker, endpoints []netip.AddrPort) (map[netip.AddrPort][]scan.BannerEvidence, error) {
	if len(endpoints) > scan.MaxBannerEndpoints {
		return nil, fmt.Errorf("banner discovery input exceeds the endpoint budget")
	}
	allowed := make(map[netip.AddrPort]bool, len(endpoints))
	var web, tls strings.Builder
	for _, endpoint := range endpoints {
		if !endpoint.Addr().Is4() || endpoint.Port() == 0 {
			return nil, fmt.Errorf("invalid banner discovery endpoint")
		}
		if allowed[endpoint] {
			continue
		}
		allowed[endpoint] = true
		address := endpoint.String()
		fmt.Fprintf(&web, "https://%s\nhttp://%s\n", address, address)
		fmt.Fprintln(&tls, address)
	}
	evidence := make(map[netip.AddrPort][]scan.BannerEvidence, len(allowed))
	webErr := s.runBannerTool(ctx, worker, &httpxBannerTool, web.String(), allowed, evidence)
	tlsErr := s.runBannerTool(ctx, worker, &tlsxBannerTool, tls.String(), allowed, evidence)
	return evidence, errors.Join(webErr, tlsErr)
}

const bannerToolDir = "/root/.masscanr-banner-tools"

func (s *SSH) installBannerTool(ctx context.Context, worker cloud.Worker, tool *bannerTool, executable string) error {
	key := [2]string{worker.ID, executable}
	s.mu.Lock()
	installed := s.bannerTools[key]
	s.mu.Unlock()
	if installed {
		return nil
	}
	payload, err := tool.load(ctx)
	if err != nil {
		return err
	}
	temporary := QuoteArgs([]string{executable + ".tmp"})
	destination := QuoteArgs([]string{executable})
	command := "umask 077; mkdir -p " + bannerToolDir + " && cat > " + temporary +
		" && chmod 0700 " + temporary + " && mv -f " + temporary + " " + destination
	if err := s.commandInput(ctx, worker, command, bytes.NewReader(payload), io.Discard, io.Discard); err != nil {
		return err
	}
	s.mu.Lock()
	if s.bannerTools == nil {
		s.bannerTools = make(map[[2]string]bool)
	}
	s.bannerTools[key] = true
	s.mu.Unlock()
	return nil
}

func (s *SSH) runBannerTool(ctx context.Context, worker cloud.Worker, tool *bannerTool, input string, allowed map[netip.AddrPort]bool, results map[netip.AddrPort][]scan.BannerEvidence) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	executable := bannerToolDir + "/" + tool.name + "-" + tool.version
	if err := s.installBannerTool(ctx, worker, tool, executable); err != nil {
		return err
	}
	// Literal addresses and a clean environment keep the probe on the supplied
	// endpoint. No redirect, TLS name expansion, or proxy options are enabled.
	command := "exec " + QuoteArgs(append([]string{
		"timeout", "40", "env", "-i", "HOME=" + bannerToolDir, "PATH=/usr/bin:/bin", executable,
	}, tool.args...))
	var output bannerOutput
	runErr := s.commandInput(ctx, worker, command, strings.NewReader(input), &output, io.Discard)
	return errors.Join(runErr, parseBannerOutput(tool, output.Bytes(), allowed, results))
}

type bannerOutput struct{ bytes.Buffer }

func (out *bannerOutput) Write(p []byte) (int, error) {
	if out.Len()+len(p) > 2<<20 {
		return 0, fmt.Errorf("excess discovery output")
	}
	return out.Buffer.Write(p)
}

func parseBannerOutput(tool *bannerTool, output []byte, allowed map[netip.AddrPort]bool, results map[netip.AddrPort][]scan.BannerEvidence) error {
	lines := bufio.NewScanner(bytes.NewReader(output))
	lines.Buffer(make([]byte, 4096), 128<<10)
	rejected := false
	for lines.Scan() {
		observation, endpoint, err := decodeBanner(tool, lines.Bytes())
		if err != nil || (observation.Protocol != "" && !allowed[endpoint]) {
			rejected = true
			continue
		}
		if observation.Protocol == "" || slices.ContainsFunc(results[endpoint], func(prior scan.BannerEvidence) bool {
			return prior.Protocol == observation.Protocol
		}) {
			continue
		}
		results[endpoint] = append(results[endpoint], observation)
	}
	if rejected {
		return errors.Join(lines.Err(), fmt.Errorf("invalid discovery output"))
	}
	return lines.Err()
}

func decodeBanner(tool *bannerTool, line []byte) (scan.BannerEvidence, netip.AddrPort, error) {
	var item struct {
		URL          string     `json:"url"`
		Status       int        `json:"status_code"`
		Title        string     `json:"title"`
		Server       string     `json:"webserver"`
		Technologies []string   `json:"tech"`
		Host         string     `json:"host"`
		IP           string     `json:"ip"`
		Port         string     `json:"port"`
		TLS          bool       `json:"probe_status"`
		Version      string     `json:"tls_version"`
		Subject      string     `json:"subject_cn"`
		Expires      *time.Time `json:"not_after"`
	}
	var noEndpoint netip.AddrPort
	var noEvidence scan.BannerEvidence
	if err := json.Unmarshal(line, &item); err != nil {
		return noEvidence, noEndpoint, err
	}
	evidence := scan.BannerEvidence{Tool: tool.name + " " + tool.version}
	if tool == &tlsxBannerTool {
		if !item.TLS {
			return noEvidence, noEndpoint, nil
		}
		host := item.IP
		if host == "" {
			host = item.Host
		}
		endpoint, err := netip.ParseAddrPort(host + ":" + item.Port)
		evidence.Protocol = "tls"
		evidence.TLSVersion = metadataText(item.Version)
		evidence.CertificateSubject = metadataText(item.Subject)
		if item.Expires != nil && !item.Expires.IsZero() {
			evidence.CertificateExpires = item.Expires
		}
		return evidence, endpoint, err
	}
	if item.Status < 100 || item.Status > 599 {
		return noEvidence, noEndpoint, nil
	}
	address, err := url.Parse(item.URL)
	if err != nil || address.User != nil || (address.Scheme != "http" && address.Scheme != "https") {
		return noEvidence, noEndpoint, fmt.Errorf("invalid discovery URL")
	}
	port := address.Port()
	if port == "" {
		port = "80"
		if address.Scheme == "https" {
			port = "443"
		}
	}
	endpoint, err := netip.ParseAddrPort(address.Hostname() + ":" + port)
	evidence.Protocol = address.Scheme
	evidence.StatusCode = item.Status
	evidence.Title = metadataText(item.Title)
	evidence.Server = metadataText(item.Server)
	for _, technology := range item.Technologies {
		value := metadataText(technology)
		if value != "" && !slices.Contains(evidence.Technologies, value) {
			evidence.Technologies = append(evidence.Technologies, value)
			if len(evidence.Technologies) == 12 {
				break
			}
		}
	}
	return evidence, endpoint, err
}

func metadataText(text string) string {
	var clean strings.Builder
	count := 0
	for _, r := range text {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			continue
		}
		if count == 160 {
			break
		}
		clean.WriteRune(r)
		count++
	}
	return strings.TrimSpace(clean.String())
}

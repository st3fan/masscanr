package remote

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/st3fan/masscanr/internal/scan"
)

func TestBannerOutputUsesOnlyObservedEndpoints(t *testing.T) {
	web := netip.MustParseAddrPort("192.0.2.1:80")
	nonstandard := netip.MustParseAddrPort("192.0.2.1:8443")
	results := make(map[netip.AddrPort][]scan.BannerEvidence)
	allowed := map[netip.AddrPort]bool{web: true, nonstandard: true}
	httpx := `{"url":"http://192.0.2.1","status_code":302,"location":"https://198.51.100.1/","webserver":"nginx","title":"Inventory","tech":["nginx","nginx"]}
{"url":"https://192.0.2.1:8443","status_code":200,"title":"<script>fixture</script>"}
{"url":"http://192.0.2.1:8443","status_code":0}
{"url":"https://198.51.100.1","status_code":200,"title":"Out of scope"}`
	if err := parseBannerOutput(&httpxBannerTool, []byte(httpx), allowed, results); err == nil || !strings.Contains(err.Error(), "invalid discovery output") {
		t.Fatalf("out-of-scope output was not reported: %v", err)
	}
	tlsx := `{"host":"192.0.2.1","port":"8443","probe_status":true,"tls_version":"tls13","subject_cn":"fixture","not_after":"2031-01-01T00:00:00Z"}
{"host":"192.0.2.1","port":"80","probe_status":false}`
	if err := parseBannerOutput(&tlsxBannerTool, []byte(tlsx), allowed, results); err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || len(results[web]) != 1 || len(results[nonstandard]) != 2 {
		t.Fatalf("identified endpoints: %+v", results)
	}
	if got := results[web][0]; got.Protocol != "http" || got.StatusCode != 302 || got.Server != "nginx" || len(got.Technologies) != 1 {
		t.Fatalf("HTTP observation: %+v", got)
	}
	if got := results[nonstandard][1]; got.Protocol != "tls" || got.TLSVersion != "tls13" ||
		got.CertificateSubject != "fixture" || got.CertificateExpires == nil {
		t.Fatalf("TLS observation: %+v", got)
	}
}

func TestMetadataTextIsBounded(t *testing.T) {
	got := metadataText("\u202e\x00\n" + strings.Repeat("é", 300))
	if got != strings.Repeat("é", 160) {
		t.Fatalf("metadata length or controls wrong: %q", got)
	}
}

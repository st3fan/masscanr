package scan

import "time"

// MaxBannerEndpoints bounds the additional application-layer work of one run.
const MaxBannerEndpoints = 100

type BannerDiscovery struct {
	State      string           `json:"state" enum:"identified,unidentified,incomplete"`
	ObservedAt time.Time        `json:"observed_at"`
	Evidence   []BannerEvidence `json:"evidence,omitempty"`
}

type BannerEvidence struct {
	Protocol           string     `json:"protocol" enum:"http,https,tls"`
	Tool               string     `json:"tool"`
	StatusCode         int        `json:"status_code,omitempty"`
	Title              string     `json:"title,omitempty"`
	Server             string     `json:"server,omitempty"`
	Technologies       []string   `json:"technologies,omitempty"`
	TLSVersion         string     `json:"tls_version,omitempty"`
	CertificateSubject string     `json:"certificate_subject,omitempty"`
	CertificateExpires *time.Time `json:"certificate_expires,omitempty"`
}

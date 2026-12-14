package main

import "strings"

// region is an Amazon marketplace: the account of a user lives in exactly
// one of them.
type region struct {
	Country string // lower-case code used by the UI and the store
	Domain  string // amazon.<Domain>
	Locale  string // language of announcements
}

// regions is sorted by country code; the UI shows it in this order.
var regions = []region{
	{"au", "com.au", "en-AU"},
	{"br", "com.br", "pt-BR"},
	{"ca", "ca", "en-CA"},
	{"de", "de", "de-DE"},
	{"es", "es", "es-ES"},
	{"fr", "fr", "fr-FR"},
	{"in", "in", "en-IN"},
	{"it", "it", "it-IT"},
	{"jp", "co.jp", "ja-JP"},
	{"mx", "com.mx", "es-MX"},
	{"nl", "nl", "nl-NL"},
	{"uk", "co.uk", "en-GB"},
	{"us", "com", "en-US"},
}

// regionFor returns the region of a country code (any case).
func regionFor(country string) (region, bool) {
	c := strings.ToLower(strings.TrimSpace(country))
	for _, r := range regions {
		if r.Country == c {
			return r, true
		}
	}
	return region{}, false
}

// assocHandle names the sign-in page of the marketplace: amazon.com uses the
// plain handle, every other marketplace the handle with its country code.
// Amazon answers 404 with an empty page for any other combination.
func (r region) assocHandle() string {
	if r.Country == "us" {
		return "amzn_dp_project_dee_ios"
	}
	return "amzn_dp_project_dee_ios_" + r.Country
}

func (r region) loginHost() string { return "www.amazon." + r.Domain }
func (r region) apiHost() string   { return "api.amazon." + r.Domain }
func (r region) alexaHost() string { return "alexa.amazon." + r.Domain }

// hostAllowed says whether a host belongs to the marketplace of r (amazon.<domain>
// or a subdomain); used so a redirect never carries credentials elsewhere.
func (r region) hostAllowed(host string) bool {
	h := strings.ToLower(host)
	d := "amazon." + r.Domain
	return h == d || strings.HasSuffix(h, "."+d)
}

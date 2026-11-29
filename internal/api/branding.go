package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ketanip/telltale/internal/modules/identity"
	"github.com/ketanip/telltale/internal/modules/identity/tokens"
)

// Colours are brand colours as #rrggbb; empty = the theme default.
type Colours struct {
	PrimaryLight string `json:"primary_light,omitempty" pattern:"^(#[0-9a-fA-F]{6})?$"`
	PrimaryDark  string `json:"primary_dark,omitempty" pattern:"^(#[0-9a-fA-F]{6})?$"`
	AccentLight  string `json:"accent_light,omitempty" pattern:"^(#[0-9a-fA-F]{6})?$"`
	AccentDark   string `json:"accent_dark,omitempty" pattern:"^(#[0-9a-fA-F]{6})?$"`
}

// BrandingAsset is a stored branding image.
type BrandingAsset struct {
	Kind        string    `json:"kind" enum:"logo_light,logo_dark,favicon"`
	ContentType string    `json:"content_type"`
	SHA256      string    `json:"sha256"`
	Size        int       `json:"size"`
	URL         string    `json:"url" doc:"Public URL of the image (no sign-in needed)."`
	UpdatedAt   time.Time `json:"updated_at"`
}

// ContrastCheck is the WCAG check of one brand colour against its page background.
type ContrastCheck struct {
	Field        string  `json:"field"`
	Colour       string  `json:"colour"`
	Background   string  `json:"background"`
	Ratio        float64 `json:"ratio"`
	Foreground   string  `json:"foreground" doc:"Text colour to put on this colour."`
	ForegroundCR float64 `json:"foreground_ratio"`
	TextOK       bool    `json:"text_ok" doc:"Also readable as text (links) on the page background (4.5:1)."`
}

// Branding is the install's branding.
type Branding struct {
	AppName    string          `json:"app_name"`
	SignInText string          `json:"sign_in_text,omitempty"`
	Colours    Colours         `json:"colours"`
	Assets     []BrandingAsset `json:"assets"`
	Contrast   []ContrastCheck `json:"contrast"`
}

type brandingOut struct{ Body Branding }

func (a *API) assetURL(kind, sha string) string {
	return a.d.Config.BaseURL() + BasePath + "/public/branding/" + kind + "?v=" + sha[:min(12, len(sha))]
}

func (a *API) brandingOut(b identity.Branding, checks []identity.ContrastCheck) Branding {
	out := Branding{AppName: b.AppName, SignInText: b.SignInText, Colours: Colours(b.Colours),
		Assets: []BrandingAsset{}, Contrast: []ContrastCheck{}}
	for _, as := range b.Assets {
		out.Assets = append(out.Assets, BrandingAsset{Kind: as.Kind, ContentType: as.ContentType, SHA256: as.SHA256,
			Size: as.Size, URL: a.assetURL(as.Kind, as.SHA256), UpdatedAt: as.UpdatedAt.UTC()})
	}
	if checks == nil {
		for _, f := range []struct{ name, colour, bg string }{
			{"primary_light", b.Colours.PrimaryLight, identity.LightBackground},
			{"accent_light", b.Colours.AccentLight, identity.LightBackground},
			{"primary_dark", b.Colours.PrimaryDark, identity.DarkBackground},
			{"accent_dark", b.Colours.AccentDark, identity.DarkBackground},
		} {
			if f.colour != "" {
				checks = append(checks, identity.Contrast(f.name, f.colour, f.bg))
			}
		}
	}
	for _, c := range checks {
		out.Contrast = append(out.Contrast, ContrastCheck(c))
	}
	return out
}

type brandingUpdateIn struct {
	Body struct {
		AppName    *string  `json:"app_name,omitempty" maxLength:"100" doc:"Empty resets to the default."`
		SignInText *string  `json:"sign_in_text,omitempty" maxLength:"2000"`
		Colours    *Colours `json:"colours,omitempty"`
	}
}

type assetKindIn struct {
	Kind string `path:"kind" enum:"logo_light,logo_dark,favicon"`
}

type assetUploadIn struct {
	Kind    string `path:"kind" enum:"logo_light,logo_dark,favicon"`
	RawBody []byte `contentType:"application/octet-stream" doc:"The image bytes: PNG, SVG or (favicon) ICO, at most 512 KB. The type is detected from the bytes."`
}

type assetOut struct{ Body BrandingAsset }

type publicAssetIn struct {
	Kind        string `path:"kind" enum:"logo_light,logo_dark,favicon"`
	Version     string `query:"v" doc:"Cache-busting version from the asset URL; ignored."`
	IfNoneMatch string `header:"If-None-Match"`
}

func imageContent() map[string]*huma.MediaType {
	bin := func() *huma.MediaType { return &huma.MediaType{Schema: &huma.Schema{Type: "string", Format: "binary"}} }
	return map[string]*huma.MediaType{identity.TypePNG: bin(), identity.TypeSVG: bin(), identity.TypeICO: bin()}
}

type publicAssetOut struct {
	Status       int
	ContentType  string `header:"Content-Type"`
	ETag         string `header:"ETag"`
	CacheControl string `header:"Cache-Control"`
	CSP          string `header:"Content-Security-Policy"`
	NoSniff      string `header:"X-Content-Type-Options"`
	Body         []byte
}

// PublicBranding is what the sign-in page shows before anyone signs in.
type PublicBranding struct {
	AppName    string          `json:"app_name"`
	SignInText string          `json:"sign_in_text,omitempty"`
	Colours    Colours         `json:"colours"`
	Assets     []BrandingAsset `json:"assets"`
}

type publicBrandingOut struct {
	CacheControl string `header:"Cache-Control"`
	Body         PublicBranding
}

func (a *API) registerBranding() {
	t := tagBranding
	reg(a, op{id: "get-branding", method: http.MethodGet, path: "/branding", tag: t, acc: read(tokens.ScopeOrgRead),
		summary: "Get branding with contrast checks"}, a.getBranding)
	reg(a, op{id: "update-branding", method: http.MethodPatch, path: "/branding", tag: t, acc: adminSession(),
		summary: "Change app name, sign-in text and brand colours",
		desc:    "Admin with a recent re-authentication. Every colour must reach 3:1 against its mode's page background.",
		errs:    []int{http.StatusBadRequest}}, a.updateBranding)
	reg(a, op{id: "upload-branding-asset", method: http.MethodPut, path: "/branding/assets/{kind}", tag: t, acc: adminSession(),
		summary: "Upload a logo or the favicon (raw image body)", maxBody: identity.MaxAssetBytes + 1024,
		errs: []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge}}, a.uploadAsset)
	reg(a, op{id: "delete-branding-asset", method: http.MethodDelete, path: "/branding/assets/{kind}", tag: t, acc: adminSession(),
		status: http.StatusNoContent, summary: "Remove a logo or the favicon (the default comes back)"}, a.deleteAsset)
	reg(a, op{id: "get-public-branding", method: http.MethodGet, path: "/public/branding", tag: t, acc: pub(),
		summary: "Branding for the sign-in page (no sign-in needed)"}, a.publicBranding)
	reg(a, op{id: "get-branding-image", method: http.MethodGet, path: "/public/branding/{kind}", tag: t, acc: pub(),
		summary: "A branding image (no sign-in needed)", errs: []int{http.StatusNotFound},
		resp: map[string]*huma.Response{
			"200": {Description: "The image (PNG, SVG or ICO).", Content: imageContent()},
			"304": {Description: "Not modified (If-None-Match matched the ETag)."},
		}}, a.publicAsset)
}

func (a *API) getBranding(ctx context.Context, _ *struct{}) (*brandingOut, error) {
	b, err := a.d.Identity.GetBranding(ctx)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &brandingOut{Body: a.brandingOut(b, nil)}, nil
}

func (a *API) updateBranding(ctx context.Context, in *brandingUpdateIn) (*brandingOut, error) {
	up := identity.BrandingUpdate{AppName: in.Body.AppName, SignInText: in.Body.SignInText}
	if in.Body.Colours != nil {
		c := identity.Colours(*in.Body.Colours)
		up.Colours = &c
	}
	b, checks, err := a.d.Identity.UpdateBranding(ctx, callerFrom(ctx).principal(), up)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &brandingOut{Body: a.brandingOut(b, checks)}, nil
}

func (a *API) uploadAsset(ctx context.Context, in *assetUploadIn) (*assetOut, error) {
	if len(in.RawBody) > identity.MaxAssetBytes {
		return nil, problem(http.StatusRequestEntityTooLarge, "too_large", "images are limited to 512 KB")
	}
	as, err := a.d.Identity.SetAsset(ctx, callerFrom(ctx).principal(), in.Kind, in.RawBody)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	return &assetOut{Body: BrandingAsset{Kind: as.Kind, ContentType: as.ContentType, SHA256: as.SHA256, Size: as.Size,
		URL: a.assetURL(as.Kind, as.SHA256), UpdatedAt: as.UpdatedAt.UTC()}}, nil
}

func (a *API) deleteAsset(ctx context.Context, in *assetKindIn) (*noContent, error) {
	if err := a.d.Identity.DeleteAsset(ctx, callerFrom(ctx).principal(), in.Kind); err != nil {
		return nil, a.fail(ctx, err)
	}
	return &noContent{}, nil
}

func (a *API) publicBranding(ctx context.Context, _ *struct{}) (*publicBrandingOut, error) {
	b, err := a.d.Identity.GetBranding(ctx)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	full := a.brandingOut(b, []identity.ContrastCheck{})
	return &publicBrandingOut{CacheControl: "no-cache",
		Body: PublicBranding{AppName: full.AppName, SignInText: full.SignInText, Colours: full.Colours, Assets: full.Assets}}, nil
}

// publicAsset serves a branding image with the headers from the identity report: a CSP that blocks scripts
// in SVGs opened directly, nosniff, the stored SHA-256 as ETag, and revalidation (the URL carries ?v=).
func (a *API) publicAsset(ctx context.Context, in *publicAssetIn) (*publicAssetOut, error) {
	as, err := a.d.Identity.GetAsset(ctx, in.Kind)
	if err != nil {
		return nil, a.fail(ctx, err)
	}
	etag := `"` + as.SHA256 + `"`
	out := &publicAssetOut{Status: http.StatusOK, ContentType: as.ContentType, ETag: etag,
		CacheControl: "public, max-age=300, must-revalidate",
		CSP:          "default-src 'none'; style-src 'unsafe-inline'", NoSniff: "nosniff", Body: as.Bytes}
	for _, t := range strings.Split(in.IfNoneMatch, ",") {
		if t = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t), "W/")); t == etag || t == "*" {
			out.Status, out.Body, out.ContentType = http.StatusNotModified, nil, ""
			break
		}
	}
	return out, nil
}

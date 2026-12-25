package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

func withLoopbackLiveEndpoints(base *spec.Registry, specDir string, env liveEnv) (*spec.Registry, error) {
	if base == nil {
		return nil, execution.UsageError("nil spec registry")
	}
	if env.kisBaseURL == "" && env.binanceRESTURL == "" && env.binanceWSURL == "" && env.binanceWSAPIURL == "" && env.hlRESTURL == "" && env.hlWSURL == "" {
		return base, nil
	}
	raw, err := loadRawSpecSlices(specDir)
	if err != nil {
		return nil, err
	}
	venues, err := patchLoopbackVenues(raw.venues, env)
	if err != nil {
		return nil, err
	}
	return spec.NewRegistry(venues, raw.instruments, raw.listings)
}

type rawSpecSlices struct {
	venues      []spec.VenueSpec
	instruments []spec.InstrumentSpec
	listings    []spec.ListingSpec
}

func loadRawSpecSlices(specDir string) (rawSpecSlices, error) {
	var fsys fs.FS
	if st, err := os.Stat(specDir); err == nil && st.IsDir() {
		fsys = os.DirFS(specDir)
	} else {
		var fErr error
		fsys, fErr = parangsae.EmbeddedMarketsFS()
		if fErr != nil {
			return rawSpecSlices{}, fErr
		}
	}
	var vf struct {
		Venues []spec.VenueSpec `json:"venues"`
	}
	var inf struct {
		Instruments []spec.InstrumentSpec `json:"instruments"`
	}
	var lf struct {
		Listings []spec.ListingSpec `json:"listings"`
	}
	if err := decodeFSJSON(fsys, "venues.json", &vf); err != nil {
		return rawSpecSlices{}, err
	}
	if err := decodeFSJSON(fsys, "instruments.json", &inf); err != nil {
		return rawSpecSlices{}, err
	}
	if err := decodeFSJSON(fsys, "listings.json", &lf); err != nil {
		return rawSpecSlices{}, err
	}
	return rawSpecSlices{venues: vf.Venues, instruments: inf.Instruments, listings: lf.Listings}, nil
}

func decodeFSJSON(fsys fs.FS, name string, dst any) error {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func patchLoopbackVenues(venues []spec.VenueSpec, env liveEnv) ([]spec.VenueSpec, error) {
	out := slices.Clone(venues)
	for i := range out {
		if err := patchOneLoopbackVenue(&out[i], env); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func patchOneLoopbackVenue(v *spec.VenueSpec, env liveEnv) error {
	switch v.VenueID {
	case spec.VenueIDKRX:
		if env.kisBaseURL != "" {
			return appendLoopbackToVenue(v, env.kisBaseURL, "/oauth2/tokenP")
		}
	case spec.VenueIDBinance:
		return patchBinanceLoopback(v, env)
	case spec.VenueIDHyperliquid:
		return patchHyperliquidLoopback(v, env)
	}
	return nil
}

func patchBinanceLoopback(v *spec.VenueSpec, env liveEnv) error {
	for _, raw := range []string{env.binanceRESTURL, env.binanceWSURL, env.binanceWSAPIURL} {
		if raw == "" {
			continue
		}
		if err := appendLoopbackToVenue(v, raw, ""); err != nil {
			return err
		}
	}
	return nil
}

func patchHyperliquidLoopback(v *spec.VenueSpec, env liveEnv) error {
	if env.hlRESTURL != "" {
		if err := appendLoopbackToVenue(v, env.hlRESTURL, "/info"); err != nil {
			return err
		}
	}
	if env.hlWSURL != "" {
		if err := appendLoopbackToVenue(v, env.hlWSURL, ""); err != nil {
			return err
		}
	}
	return nil
}

func appendLoopbackToVenue(v *spec.VenueSpec, rawURL, readPostPath string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !venuehttp.IsLoopbackHost(u.Hostname()) {
		return execution.UsageError(fmt.Sprintf("invalid non-loopback test URL %q", rawURL))
	}
	v.AllowedEndpointsByEnv = maps.Clone(v.AllowedEndpointsByEnv)
	if v.AllowedEndpointsByEnv == nil {
		v.AllowedEndpointsByEnv = make(map[spec.Env][]spec.EndpointSpec)
	}
	ep := spec.EndpointSpec{Scheme: u.Scheme, Host: u.Host, Path: "/"}
	for _, envName := range []spec.Env{spec.EnvPaper, spec.EnvLive} {
		v.AllowedEndpointsByEnv[envName] = append(slices.Clone(v.AllowedEndpointsByEnv[envName]), ep)
	}
	if readPostPath != "" {
		v.ReadOrAuthPostEndpointsByEnv = maps.Clone(v.ReadOrAuthPostEndpointsByEnv)
		if v.ReadOrAuthPostEndpointsByEnv == nil {
			v.ReadOrAuthPostEndpointsByEnv = make(map[spec.Env][]spec.EndpointSpec)
		}
		basePath := strings.TrimRight(u.Path, "/")
		tokEP := spec.EndpointSpec{Scheme: u.Scheme, Host: u.Host, Path: basePath + readPostPath}
		for _, envName := range []spec.Env{spec.EnvPaper, spec.EnvLive} {
			v.ReadOrAuthPostEndpointsByEnv[envName] = append(slices.Clone(v.ReadOrAuthPostEndpointsByEnv[envName]), tokEP)
		}
	}
	return nil
}

package spec

import "testing"

func TestValidateVenueSpecRejectsBadEndpointsAndTimezone(t *testing.T) {
	reg, err := LoadRegistry("../../spec/markets")
	if err != nil {
		t.Fatalf("load registry: %v", err)
	}
	v, err := reg.Venue(VenueIDKRX)
	if err != nil {
		t.Fatalf("venue KRX: %v", err)
	}

	badQuery := v
	badQuery.ReadOrAuthPostEndpointsByEnv = map[Env][]EndpointSpec{
		EnvLive: {{Scheme: "https", Host: "api.example.com", Path: "/v1/orders?foo=1"}},
	}
	if err := validateVenueSpec(badQuery); err == nil {
		t.Fatalf("expected query string in endpoint path to fail validation")
	}

	badDotDot := v
	badDotDot.AllowedEndpointsByEnv = map[Env][]EndpointSpec{
		EnvLive: {{Scheme: "https", Host: "api.example.com", Path: "/v1/../secret"}},
	}
	if err := validateVenueSpec(badDotDot); err == nil {
		t.Fatalf("expected .. traversal in endpoint path to fail validation")
	}

	badTZ := v
	badTZ.RolloverRule.Timezone = "Invalid/NoSuchZone"
	if err := validateVenueSpec(badTZ); err == nil {
		t.Fatalf("expected invalid rollover timezone to fail validation")
	}
}

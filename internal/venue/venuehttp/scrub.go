package venuehttp

import (
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const redacted = "[REDACTED]"

type Scrubber struct {
	Names   []string
	Secrets []string
}

func redactNamedValue(s, name string) string {
	named := regexp.MustCompile("(?i)(" + regexp.QuoteMeta(name) + "=)[^& \"'\t\r\n)\\]}]*")
	return named.ReplaceAllString(s, "${1}"+redacted)
}

func (s Scrubber) Text(text string) string {
	for _, name := range s.Names {
		if name == "" {
			continue
		}
		text = redactNamedValue(text, name)
	}
	for _, secret := range s.Secrets {
		if secret == "" {
			continue
		}
		text = strings.ReplaceAll(text, url.QueryEscape(secret), redacted)
		text = strings.ReplaceAll(text, secret, redacted)
	}
	return text
}

func (s Scrubber) requestURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return s.Text(rawURL)
	}
	u.User = nil
	if u.RawQuery != "" {
		query := u.Query()
		for name := range query {
			if slices.ContainsFunc(s.Names, func(known string) bool { return strings.EqualFold(known, name) }) {
				query.Set(name, "REDACTED")
			}
		}
		u.RawQuery = query.Encode()
	}
	return s.Text(u.String())
}

func (s Scrubber) Error(err error) error {
	if err == nil {
		return nil
	}
	var reqErr *url.Error
	if errors.As(err, &reqErr) {
		return &url.Error{Op: reqErr.Op, URL: s.requestURL(reqErr.URL), Err: s.cause(reqErr.Err)}
	}
	return s.cause(err)
}

func (s Scrubber) cause(err error) error {
	if err == nil {
		return nil
	}
	orig := err.Error()
	if clean := s.Text(orig); clean != orig {
		return errors.New(clean)
	}
	return err
}

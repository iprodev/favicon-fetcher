// Package discovery finds out which icons a web page has.
package discovery

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"errors"
	"io"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/publicsuffix"

	"faviconsvc/internal/security"
)

const (
	// maxIcons is how many icons of a page are looked at. Pages that offer
	// every size there is have about 20.
	maxIcons = 32
	// maxInline is how many of them may be part of the page itself, and
	// maxInlineSize how long those may be.
	maxInline     = 3
	maxInlineSize = 128 << 10
)

// Icon is an icon that a page says it has.
type Icon struct {
	// URL is the address, or a data: URL with the icon itself.
	URL string `json:"url"`
	// Size is the longest side that the page states, or 0.
	Size int `json:"size,omitempty"`
	// Vector means that it is a drawing, which looks good in any size.
	Vector bool `json:"vector,omitempty"`
	// Touch means that it is for the home screen of a phone. These often have
	// a background and wide margins.
	Touch bool `json:"touch,omitempty"`
	// Dark means that it is for dark pages only.
	Dark bool `json:"dark,omitempty"`
}

// Parse returns the icons in the head of an HTML page, in the order of the page.
// Base is the address that the page came from, after any redirects.
//
// It stops reading where the head ends, unless it has found nothing by then. If
// the page breaks off, it returns what it has found with the error.
func Parse(page io.Reader, base *url.URL) ([]Icon, error) {
	var icons []Icon
	inline, based := 0, false
	z := html.NewTokenizer(page)
	z.SetMaxBuf(1 << 20)
	for {
		switch z.Next() {
		case html.ErrorToken:
			err := z.Err()
			if errors.Is(err, io.EOF) || errors.Is(err, html.ErrBufferExceeded) {
				err = nil
			}
			return resolve(icons, base), err
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "head" && len(icons) > 0 {
				return resolve(icons, base), nil
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, more := z.TagName()
			switch string(name) {
			case "body":
				if len(icons) > 0 {
					return resolve(icons, base), nil
				}
			case "base":
				for more && !based {
					var key, value []byte
					key, value, more = z.TagAttr()
					if string(key) == "href" {
						if u, err := base.Parse(strings.TrimSpace(string(value))); err == nil {
							base, based = u, true
						}
					}
				}
			case "link":
				icon, ok := parseLink(z, more)
				if !ok || len(icons) == maxIcons {
					continue
				}
				if isInline(icon.URL) {
					if inline++; inline > maxInline || len(icon.URL) > maxInlineSize {
						continue
					}
				}
				icons = append(icons, icon)
			}
		}
	}
}

// parseLink reads the attributes of a <link> element.
func parseLink(z *html.Tokenizer, more bool) (icon Icon, ok bool) {
	for more {
		var key, value []byte
		key, value, more = z.TagAttr()
		switch string(key) {
		case "rel":
			for word := range strings.FieldsSeq(strings.ToLower(string(value))) {
				switch word {
				case "icon":
					ok, icon.Touch = true, false
				case "apple-touch-icon", "apple-touch-icon-precomposed":
					icon.Touch = !ok
					ok = true
				}
			}
		case "href":
			icon.URL = strings.TrimSpace(string(value))
		case "sizes":
			icon.Size = largest(string(value))
		case "type":
			icon.Vector = icon.Vector || strings.Contains(strings.ToLower(string(value)), "svg")
		case "media":
			icon.Dark = strings.Contains(strings.ReplaceAll(strings.ToLower(string(value)), " ", ""), "color-scheme:dark")
		}
	}
	return icon, ok && icon.URL != ""
}

// largest reads sizes such as "16x16 32x32" and returns the longest side.
func largest(sizes string) (side int) {
	for size := range strings.FieldsSeq(strings.ToLower(sizes)) {
		width, height, _ := strings.Cut(size, "x")
		w, _ := strconv.Atoi(width)
		h, _ := strconv.Atoi(height)
		side = max(side, w, h)
	}
	return side
}

// resolve completes the addresses. It leaves out those that cannot be used, and
// puts icons with the same address together.
func resolve(icons []Icon, base *url.URL) []Icon {
	found := icons[:0]
	for _, icon := range icons {
		if isInline(icon.URL) {
			icon.Vector = icon.Vector || strings.HasPrefix(strings.ToLower(icon.URL[5:min(len(icon.URL), 20)]), "image/svg")
		} else {
			u, err := base.Parse(icon.URL)
			if err != nil || !security.IsAllowedScheme(u) || u.Host == "" {
				continue
			}
			u.Fragment, u.RawFragment = "", ""
			icon.URL = u.String()
			icon.Vector = icon.Vector || strings.EqualFold(extension(icon.URL), ".svg")
		}
		if i := slices.IndexFunc(found, func(other Icon) bool { return other.URL == icon.URL }); i >= 0 {
			same := &found[i]
			same.Size = max(same.Size, icon.Size)
			same.Vector = same.Vector || icon.Vector
			same.Touch = same.Touch && icon.Touch
			same.Dark = same.Dark && icon.Dark
			continue
		}
		found = append(found, icon)
	}
	return found
}

func isInline(address string) bool {
	return len(address) >= 5 && strings.EqualFold(address[:5], "data:")
}

// Inline returns the icon itself if it is part of the page.
func (i Icon) Inline() (file []byte, ok bool) {
	if !isInline(i.URL) {
		return nil, false
	}
	kind, data, _ := strings.Cut(i.URL[5:], ",")
	file = unescape(data)
	if !strings.HasSuffix(strings.ToLower(strings.TrimSpace(kind)), ";base64") {
		return file, true
	}
	file = bytes.Map(func(r rune) rune {
		if r <= ' ' || r == '=' {
			return -1
		}
		return r
	}, file)
	n, _ := base64.RawStdEncoding.Decode(file, file)
	return file[:n], true
}

// unescape decodes %20 and the like. Browsers leave a % alone that does not
// belong to such a code, and pages rely on it.
func unescape(s string) []byte {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b = append(b, byte(v))
				i += 2
				continue
			}
		}
		b = append(b, s[i])
	}
	return b
}

// LikelySize returns the size that an icon probably has, as far as one can tell
// without downloading it.
func (i Icon) LikelySize() int {
	switch {
	case i.Size > 0:
		return i.Size
	case i.Touch:
		return 180
	case strings.EqualFold(extension(i.URL), ".ico"):
		return 48
	}
	return 64
}

func extension(address string) string {
	address, _, _ = strings.Cut(address, "?")
	return path.Ext(address)
}

// Rank sorts icons so that the one to try first for a size comes first.
//
// A drawing is best. Then come icons that are large enough, the smallest first,
// because that is the least to download and to scale. Then the others, the
// largest first.
func Rank(icons []Icon, size int) []Icon {
	icons = slices.Clone(icons)
	slices.Reverse(icons) // of two equal icons, browsers use the last one
	slices.SortStableFunc(icons, func(a, b Icon) int {
		return cmp.Or(cmp.Compare(a.tier(size), b.tier(size)), cmp.Compare(a.cost(size), b.cost(size)))
	})
	return icons
}

func (i Icon) tier(size int) int {
	tier := 2
	if i.Vector {
		tier = 0
	} else if i.LikelySize() >= size {
		tier = 1
	}
	if i.Dark {
		tier += 3
	}
	return tier
}

func (i Icon) cost(size int) int {
	side := i.LikelySize()
	switch {
	case i.Vector:
		return 0
	case side < size:
		return -side
	case i.Touch:
		return 2 * side // rather a normal icon, unless that is very large
	}
	return side
}

// Parent returns the main name of a website for a name below it, such as
// docker.com for app.docker.com. It returns "" if there is none: names such as
// co.uk and github.io belong to nobody in particular.
func Parent(host string) string {
	parent, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil || parent == host || "www."+parent == host {
		return ""
	}
	return parent
}

package icons

import (
	"context"
	"net/url"
	"regexp"
	"slices"
	"time"

	"faviconsvc/internal/cache"
	"faviconsvc/internal/discovery"
	"faviconsvc/internal/image"
	"faviconsvc/pkg/metrics"
)

// maxTries is how many icons of one page are tried at most. The first one is
// usually right.
const maxTries = 5

// busyTime is when to try again if there were too many other visits.
const busyTime = 30 * time.Second

// visit is a search for the icon of a page in one size.
type visit struct {
	*Service
	ctx  context.Context
	size int
	last Icon // the result of the last visit

	best  *candidate
	tried map[string]bool
	// retry is when something that has failed now may work.
	retry time.Time
}

// candidate is an icon that can be used.
type candidate struct {
	file    *file
	natural int            // longest side in the file, 0 for a drawing
	picture *image.Picture // nil if the file is the same as last time
	until   time.Time      // when to look again
}

// run looks for an icon in the places where websites have them, and stops when
// it has a good one.
func (v *visit) run(address *url.URL) {
	v.search(address)
	if parent := discovery.Parent(address.Hostname()); v.best == nil && parent != "" {
		v.search(&url.URL{Scheme: "https", Host: parent, Path: "/"})
	}
}

// search looks at a page, at the front page if that page names no icon, and at
// /favicon.ico.
func (v *visit) search(address *url.URL) {
	p := v.open(address)
	if p == nil || !p.Reached && len(p.Icons) == 0 {
		return
	}
	if signIn.MatchString(p.URL) && origin(p.URL).Host != address.Host {
		// The page belongs to another service, such as accounts.google.com.
		if v.try(favicon(p.Address), time.Time{}); v.best != nil {
			return
		}
	}
	v.pageIcons(p)
	if len(p.Icons) == 0 && address.RequestURI() != "/" {
		if front := v.open(origin(p.Address)); front != nil {
			v.pageIcons(front)
		}
	}
	v.try(favicon(p.URL), time.Time{})
	v.try(favicon(p.Address), time.Time{})
}

// signIn matches the addresses of pages where one has to sign in.
var signIn = regexp.MustCompile(`^https?://((accounts?|login|passport|signin|auth|sso|idp?)\.|[^?]*/(?i:log-?in|sign-?in|auth|oauth2?|sso)([/?.;]|$))`)

// origin returns the front page of the website that a page belongs to.
func origin(address string) *url.URL {
	u, err := url.Parse(address)
	if err != nil {
		return &url.URL{}
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}
}

// favicon returns the icon that a website has if its pages name none. For a
// page without an address it returns an icon without one.
func favicon(address string) discovery.Icon {
	at := origin(address)
	if at.Host == "" {
		return discovery.Icon{}
	}
	at.Path = "/favicon.ico"
	return discovery.Icon{URL: at.String()}
}

// open returns a page. Of websites that do not answer over https it tries http,
// and the other way round.
func (v *visit) open(address *url.URL) *page {
	p, err := v.page(v.ctx, address.String())
	if err != nil {
		v.tryAgain(time.Now().Add(busyTime))
		return nil
	}
	if !p.Reached && p.Exists && len(p.Icons) == 0 {
		other := *address
		other.Scheme = map[string]string{"https": "http", "http": "https"}[address.Scheme]
		if q, err := v.page(v.ctx, other.String()); err == nil && q.Reached {
			p = q
		}
	}
	if p.Temporary {
		v.tryAgain(p.Next)
	}
	return p
}

func (v *visit) tryAgain(at time.Time) { v.retry = earliest(v.retry, at) }

// earliest returns the earlier time. A time that is not set does not count.
func earliest(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

// pageIcons tries the icons that a page names.
func (v *visit) pageIcons(p *page) {
	icons := p.Icons
	if len(icons) > 0 && !slices.ContainsFunc(icons, func(i discovery.Icon) bool { return !i.Touch }) {
		// Icons for the home screen are not what browsers show on a tab.
		icons = append(slices.Clip(icons), favicon(p.URL))
	}
	for i, icon := range discovery.Rank(icons, v.size) {
		if i == maxTries {
			return
		}
		v.try(icon, p.Next)
	}
}

// enough reports whether the best icon does not have to be scaled up.
func (v *visit) enough() bool {
	return v.best != nil && (v.best.natural == 0 || v.best.natural >= v.size)
}

// try looks at an icon, unless it can hardly be better than the best so far.
// Until is when the page that names it is visited again.
func (v *visit) try(icon discovery.Icon, until time.Time) {
	if icon.URL == "" || v.enough() || v.tried[icon.URL] || v.ctx.Err() != nil {
		return
	}
	if v.best != nil && (icon.Dark || !icon.Vector && icon.LikelySize() <= v.best.natural) {
		return
	}
	v.tried[icon.URL] = true
	metrics.CandidatesProcessed.Add(1)

	f, err := v.fileOf(icon)
	if err != nil {
		v.tryAgain(time.Now().Add(busyTime))
		return
	}
	if f.Temporary {
		v.tryAgain(f.Next)
	}
	if f.ID == "" {
		return
	}
	c := &candidate{file: f, until: earliest(until, f.Next)}
	if f.ID == v.last.ID {
		c.natural = v.last.Natural
	} else {
		c.picture, c.natural, err = image.Render(v.ctx, f.data, v.size)
		if err != nil {
			if v.ctx.Err() == nil {
				v.unusable(f, err)
			}
			return
		}
	}
	if v.best == nil || c.natural == 0 || c.natural > v.best.natural {
		v.best = c
	}
}

// fileOf returns the file of an icon, which may be part of the page.
func (v *visit) fileOf(icon discovery.Icon) (*file, error) {
	data, inline := icon.Inline()
	if !inline {
		return v.file(v.ctx, icon.URL)
	}
	return &file{ID: cache.Name(data), check: check{Checked: time.Now()}, data: data}, nil
}

// answer returns the result of the visit.
func (v *visit) answer(k key) Icon {
	now := time.Now()
	if v.best != nil {
		icon, err := v.last, error(nil)
		if v.best.picture != nil {
			icon, err = encode(v.ctx, v.best.picture, k.kind)
		}
		if err == nil {
			from := v.best.file
			icon.State, icon.Checked, icon.Until = Found, from.Checked, earliest(v.best.until, v.retry)
			if from.Temporary {
				icon.State = Stale
			}
			icon.Source, icon.ID, icon.Natural = from.Address, from.ID, v.best.natural
			icon.Modified = v.last.Modified
			if icon.ETag != v.last.ETag || icon.Modified.IsZero() {
				icon.Modified = now
			}
			return icon
		}
	}

	state, until := Failed, v.retry
	if v.ctx.Err() != nil {
		until = earliest(until, v.soon())
	}
	if until.IsZero() {
		state, until = Missing, v.later()
	}
	icon := v.last
	if icon.ID != "" && now.Sub(icon.Checked) < keepOld {
		icon.State = Stale
	} else {
		icon = v.Default(k.size, k.kind, state)
	}
	icon.Until = until
	return icon
}

package icons

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"faviconsvc/internal/cache"
	"faviconsvc/internal/discovery"
	"faviconsvc/internal/fetch"
	"faviconsvc/internal/image"
	"faviconsvc/pkg/logger"
	"faviconsvc/pkg/metrics"
)

// Everything on disk is a line of JSON, with the icon after it if there is one.

func (s *Service) load(folder cache.Folder, name string, record any) (data []byte, ok bool) {
	content, ok := s.disk.Read(folder, name)
	if !ok {
		return nil, false
	}
	line, data, _ := bytes.Cut(content, []byte("\n"))
	return data, json.Unmarshal(line, record) == nil
}

func (s *Service) save(folder cache.Folder, name string, record any, data []byte) {
	line, err := json.Marshal(record)
	if err == nil {
		err = s.disk.Write(folder, name, line, []byte("\n"), data)
	}
	if err != nil {
		// It works without the disk, only slower.
		logger.Warn("Cannot store in the cache: %v", err)
	}
}

func (s *Service) loadAnswer(k key) (Icon, bool) {
	var icon Icon
	body, ok := s.load(cache.Icons, k.name(), &icon)
	if !ok || icon.State > Failed {
		return Icon{}, false
	}
	if !s.fresh(icon.Until) {
		icon.Until = time.Time{}
	}
	if icon.isDefault() {
		until := icon.Until
		icon = s.Default(k.size, k.kind, icon.State)
		icon.Until = until
		return icon, true
	}
	if etag(body) != icon.ETag {
		return Icon{}, false // the file is damaged
	}
	icon.Body, icon.Kind = body, image.Detect(body)
	return icon, true
}

func (s *Service) saveAnswer(k key, icon Icon) {
	record := struct {
		Page string `json:"page"` // for people who look into the files
		Icon
	}{k.page, icon}
	if icon.isDefault() {
		record.Icon = Icon{State: icon.State, Until: icon.Until}
		icon.Body = nil
	}
	s.save(cache.Icons, k.name(), record, icon.Body)
}

// check says how the last attempt to get something from a website went.
type check struct {
	// Checked is when it last succeeded, Next when to try again.
	Checked time.Time `json:"checked,omitzero"`
	Next    time.Time `json:"next"`
	// Temporary means that the last attempt failed but may work soon.
	Temporary bool `json:"temporary,omitempty"`
}

// page is what is known about a web page.
type page struct {
	Address string `json:"address"`
	// URL is the address after redirects.
	URL     string           `json:"url,omitempty"`
	Version fetch.Version    `json:"version,omitzero"`
	Icons   []discovery.Icon `json:"icons,omitempty"`
	check
	// Reached means that the website answered, Exists that there is a server
	// under its name.
	Reached bool `json:"reached,omitempty"`
	Exists  bool `json:"exists,omitempty"`
}

// file is what is known about an icon file.
type file struct {
	Address string        `json:"address"`
	Version fetch.Version `json:"version,omitzero"`
	// ID is the name of the content. It is empty if that is not a usable icon.
	ID string `json:"id,omitempty"`
	check
	data []byte
}

// soon is when to try again what may work then, later what has definitely
// failed, and nextDay what has worked.
func (s *Service) soon() time.Time    { return time.Now().Add(min(s.ttl, 5*time.Minute)) }
func (s *Service) later() time.Time   { return time.Now().Add(min(s.ttl/4, 6*time.Hour)) }
func (s *Service) nextDay() time.Time { return time.Now().Add(s.ttl) }

// fresh reports whether it is not yet time to look again. A time that is too
// far away was stored when the TTL was longer.
func (s *Service) fresh(next time.Time) bool {
	return time.Now().Before(next) && !next.After(s.nextDay())
}

var errBusy = errors.New("too many downloads")

// download waits until not too many other files are being downloaded.
func (s *Service) download() (done func(), err error) {
	select {
	case s.downloads <- struct{}{}:
	case <-time.After(maxWait):
		return nil, errBusy
	}
	return func() { <-s.downloads }, nil
}

// page returns what is known about a page. It visits the page if that is not
// known yet or too old. An error means that there was no chance to visit it.
func (s *Service) page(ctx context.Context, address string) (*page, error) {
	name := cache.Name("page " + address)
	known := func() (*page, bool) {
		p := &page{}
		_, ok := s.load(cache.Pages, name, p)
		return p, ok && s.fresh(p.Next)
	}
	if p, ok := known(); ok {
		return p, nil
	}
	return s.pages.Do(ctx, address, func(ctx context.Context) (*page, error) {
		old, ok := known()
		if ok {
			return old, nil // another visitor was a little earlier
		}
		done, err := s.download()
		if err != nil {
			return nil, err
		}
		defer done()
		p := s.visitPage(ctx, address, old)
		if p.Exists { // names that do not exist are quick to ask for again
			s.save(cache.Pages, name, p, nil)
		}
		return p, nil
	})
}

func (s *Service) visitPage(ctx context.Context, address string, old *page) *page {
	p := &page{Address: address}
	var version fetch.Version
	if len(old.Icons) > 0 {
		version = old.Version
	}
	answer, err := s.web.Page(ctx, address, version)
	if err == nil {
		p.URL, p.Version = answer.URL.String(), answer.Version
		p.Icons, err = discovery.Parse(answer.Body, answer.URL)
		_ = answer.Body.Close()
		if len(p.Icons) > 0 {
			err = nil // enough of the page has arrived
		}
		metrics.CandidatesFound.Add(int64(len(p.Icons)))
	}
	unchanged := errors.Is(err, fetch.ErrNotModified)
	if err != nil {
		logger.Debug("%s: %v", address, err)
		if len(old.Icons) > 0 && (unchanged || time.Since(old.Checked) < keepOld) {
			*p = *old
		}
	}
	if err == nil || unchanged {
		p.Checked = time.Now()
	}
	p.Reached, p.Exists, p.Temporary = fetch.Reached(err), fetch.Exists(err), fetch.Temporary(err)
	switch {
	case p.Temporary:
		p.Next = s.soon()
	case len(p.Icons) == 0:
		p.Next = s.later()
	default:
		p.Next = s.nextDay()
	}
	return p
}

// file returns an icon file. It downloads the file if it is not known yet or
// too old. An error means that there was no chance to download it.
func (s *Service) file(ctx context.Context, address string) (*file, error) {
	name := cache.Name("file " + address)
	known := func() (*file, bool) {
		f := &file{}
		data, ok := s.load(cache.Files, name, f)
		if ok && f.ID != "" {
			if ok = f.ID == cache.Name(data); !ok {
				f = &file{} // the file is damaged
			}
			f.data = data
		}
		return f, ok && s.fresh(f.Next)
	}
	if f, ok := known(); ok {
		return f, nil
	}
	return s.files.Do(ctx, address, func(ctx context.Context) (*file, error) {
		old, ok := known()
		if ok {
			return old, nil // another visitor was a little earlier
		}
		done, err := s.download()
		if err != nil {
			return nil, err
		}
		defer done()
		f := s.downloadFile(ctx, address, old)
		s.save(cache.Files, name, f, f.data)
		return f, nil
	})
}

func (s *Service) downloadFile(ctx context.Context, address string, old *file) *file {
	metrics.IconFetches.Add(1)
	f := &file{Address: address}
	var version fetch.Version
	if old.ID != "" {
		version = old.Version
	}
	data, version, err := s.web.Icon(ctx, address, version)
	switch {
	case err == nil && image.Detect(data) != image.Unknown:
		f.Version, f.ID, f.data = version, cache.Name(data), data
	case err == nil:
		metrics.UnusableIcons.Add(1)
		logger.Debug("%s: not a picture", address)
	case errors.Is(err, fetch.ErrNotModified):
		*f = *old
	default:
		metrics.IconFetchErrors.Add(1)
		logger.Debug("%s: %v", address, err)
		f.Temporary = fetch.Temporary(err)
		if f.Temporary && old.ID != "" && time.Since(old.Checked) < keepOld {
			*f = *old
			f.Temporary = true
		}
	}
	switch {
	case f.Temporary:
		f.Next = s.soon()
	case f.ID == "":
		f.Next = s.later()
	default:
		f.Checked, f.Next = time.Now(), s.nextDay()
	}
	return f
}

// unusable notes that a file turned out to be no icon, so that nobody tries it
// again soon.
func (s *Service) unusable(f *file, err error) {
	metrics.UnusableIcons.Add(1)
	if f.Address == "" {
		return // it is part of a page
	}
	logger.Debug("%s: %v", f.Address, err)
	bad := &file{Address: f.Address, check: check{Next: s.later()}}
	s.save(cache.Files, cache.Name("file "+f.Address), bad, nil)
}

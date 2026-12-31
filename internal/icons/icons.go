// Package icons finds the icons of websites and keeps them in the sizes and
// formats that visitors ask for.
//
// A visitor only waits for a website that is asked for the first time. After
// that the answer comes from memory or from disk. When it is old, it is still
// used while the website is asked, in the background, whether it has changed.
package icons

import (
	"context"
	"net/url"
	"runtime/debug"
	"strconv"
	"time"

	"faviconsvc/internal/cache"
	"faviconsvc/internal/fetch"
	"faviconsvc/internal/image"
	"faviconsvc/pkg/logger"
	"faviconsvc/pkg/metrics"
)

const (
	// maxVisit is the longest that a visitor waits for a website.
	maxVisit = 15 * time.Second
	// maxDownload is the longest that one file may take, with up to maxWait
	// until it is its turn.
	maxDownload = 10 * time.Second
	maxWait     = 3 * time.Second
	// maxSecondVisit is the longest that a visitor waits for a website that
	// had no icon the last time.
	maxSecondVisit = 2 * time.Second

	// maxDownloads is how many files are downloaded at once, and maxRefreshes
	// how many old icons are checked at once.
	maxDownloads = 64
	maxRefreshes = 16

	// keepOld is how long an icon is used after its website has stopped
	// answering or has lost it.
	keepOld = 7 * 24 * time.Hour

	// restTime is when unused memory goes back to the system.
	restTime = 10 * time.Second

	// drawing is the version of the way icons are drawn. With another version,
	// stored answers are made again.
	drawing = "1"
)

// State says how good an answer is.
type State uint8

// The states of an answer.
const (
	// Found means that this is the icon of the website.
	Found State = iota
	// Stale means that it was, but that this could not be checked lately.
	Stale
	// Missing means that the website has no icon. This is the default one.
	Missing
	// Failed means that the website could not be asked. This is the default one.
	Failed
)

// Icon is an icon that is ready to be sent.
type Icon struct {
	Body []byte     `json:"-"`
	Kind image.Kind `json:"-"`
	ETag string     `json:"etag,omitempty"`
	// Modified is when the icon last changed. It is not set for the default one.
	Modified time.Time `json:"modified,omitzero"`
	State    State     `json:"state"`

	// Until is when it is time for a check, Checked when the last one succeeded.
	Until   time.Time `json:"until"`
	Checked time.Time `json:"checked,omitzero"`
	// Source is the address of the icon file, unless it is part of the page. ID
	// is the name of its content, Natural the longest side of the picture.
	Source  string `json:"source,omitempty"`
	ID      string `json:"id,omitempty"`
	Natural int    `json:"natural,omitempty"`
}

// isDefault reports whether this is the icon that stands in for a missing one.
func (i Icon) isDefault() bool { return i.State == Missing || i.State == Failed }

// Service answers requests for icons.
type Service struct {
	ttl  time.Duration
	disk *cache.Disk
	web  *fetch.Client

	memory   *cache.Memory[key, Icon]
	defaults *cache.Memory[key, Icon] // for pages without address
	answers  cache.Flight[key, Icon]
	pages    cache.Flight[string, *page]
	files    cache.Flight[string, *file]

	downloads chan struct{}
	refreshes chan struct{}
	// rest runs some time after the last visit.
	rest *time.Timer
}

// Config has the parts and settings of a Service.
type Config struct {
	// TTL is how long an icon is used before the website is asked again.
	TTL time.Duration
	// Memory is how many bytes of icons are kept in memory.
	Memory int
	Disk   *cache.Disk
	Web    *fetch.Client
}

// New returns a Service.
func New(c Config) *Service {
	return &Service{
		ttl:       c.TTL,
		disk:      c.Disk,
		web:       c.Web,
		memory:    cache.NewMemory[key, Icon](c.Memory),
		defaults:  cache.NewMemory[key, Icon](1 << 20),
		answers:   cache.Flight[key, Icon]{Limit: maxVisit},
		pages:     cache.Flight[string, *page]{Limit: maxDownload},
		files:     cache.Flight[string, *file]{Limit: maxDownload},
		downloads: make(chan struct{}, maxDownloads),
		refreshes: make(chan struct{}, maxRefreshes),
		// Making icons leaves up to 100 MB of garbage. Without this, it would
		// stay for minutes when there is nothing more to do.
		rest: time.AfterFunc(restTime, debug.FreeOSMemory),
	}
}

// key is what a visitor asks for.
type key struct {
	page string
	size int
	kind image.Kind
}

// name is where the answer is stored.
func (k key) name() string {
	return cache.Name("icon " + drawing + " " + k.kind.Type() + " " + strconv.Itoa(k.size) + " " + k.page)
}

// Get returns the icon of a page. There always is one: if nothing else, the
// default icon.
func (s *Service) Get(ctx context.Context, address *url.URL, size int, kind image.Kind) Icon {
	k := key{address.String(), size, kind}
	hits := &metrics.MemoryHits
	icon, known := s.memory.Get(k)
	if !known {
		hits = &metrics.DiskHits
		if icon, known = s.loadAnswer(k); known {
			s.remember(k, icon)
		}
	}

	now := time.Now()
	switch {
	case known && now.Before(icon.Until):
		hits.Add(1)
		return icon
	case known && !icon.isDefault() && now.Sub(icon.Checked) < keepOld+s.ttl:
		hits.Add(1)
		s.refresh(k, address, icon)
		icon.State = Stale
		return icon
	}

	metrics.CacheMisses.Add(1)
	if known && icon.isDefault() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, maxSecondVisit)
		defer cancel()
	}
	found, err := s.answers.Do(ctx, k, func(ctx context.Context) (Icon, error) {
		return s.find(ctx, k, address, icon), nil
	})
	switch {
	case err == nil:
		return found
	case known && icon.isDefault():
		return icon
	default:
		return s.Default(size, kind, Failed)
	}
}

// refresh checks an old icon in the background. If there is too much to do, it
// leaves that to the next visitor.
func (s *Service) refresh(k key, address *url.URL, old Icon) {
	select {
	case s.refreshes <- struct{}{}:
	default:
		return
	}
	started := s.answers.Start(k, func(ctx context.Context) (Icon, error) {
		defer func() { <-s.refreshes }()
		return s.find(ctx, k, address, old), nil
	})
	if !started {
		<-s.refreshes
	}
}

// find visits the website. Last is the answer up to now, if there is one.
func (s *Service) find(ctx context.Context, k key, address *url.URL, last Icon) Icon {
	defer s.rest.Reset(restTime)
	start := time.Now()
	if icon, ok := s.memory.Get(k); ok && start.Before(icon.Until) {
		return icon // another visitor was a little earlier
	}
	v := visit{Service: s, ctx: ctx, size: k.size, last: last, tried: map[string]bool{}}
	v.run(address)
	icon := v.answer(k)
	s.remember(k, icon)
	s.saveAnswer(k, icon)
	if logger.Enabled(logger.DEBUG) {
		logger.Debug("%s: %s icon from %q, %d bytes, took %v", k.page, icon.State, icon.Source, len(icon.Body), time.Since(start))
	}
	return icon
}

// String returns the name of a state.
func (s State) String() string {
	return [...]string{"found", "stale", "default (missing)", "default (failed)"}[s]
}

// remember keeps an answer in memory.
func (s *Service) remember(k key, icon Icon) {
	const overhead = 300 // of the item, the key and the texts in the icon
	size := overhead + len(k.page) + len(icon.Source)
	if !icon.isDefault() { // those share one picture
		size += len(icon.Body)
	}
	s.memory.Put(k, icon, size)
}

// Default returns the default icon.
func (s *Service) Default(size int, kind image.Kind, state State) Icon {
	k := key{"", size, kind}
	icon, ok := s.defaults.Get(k)
	if !ok {
		var err error
		icon, err = s.answers.Do(context.Background(), k, func(ctx context.Context) (Icon, error) {
			return encode(ctx, image.Default(size), kind)
		})
		if err == nil {
			s.defaults.Put(k, icon, len(icon.Body))
		} else {
			logger.Error("Cannot make the default icon: %v", err)
			icon = Icon{Body: image.DefaultPNG, Kind: image.PNG, ETag: etag(image.DefaultPNG)}
		}
	}
	icon.State = state
	return icon
}

// encode makes an answer of a picture.
func encode(ctx context.Context, picture *image.Picture, kind image.Kind) (Icon, error) {
	body, err := image.Encode(ctx, picture, kind)
	if err != nil && ctx.Err() == nil && kind != image.PNG {
		logger.Error("Cannot write %s: %v", kind.Type(), err)
		kind = image.PNG
		body, err = image.Encode(ctx, picture, kind)
	}
	return Icon{Body: body, Kind: kind, ETag: etag(body)}, err
}

func etag(body []byte) string { return `"` + cache.Name(body) + `"` }

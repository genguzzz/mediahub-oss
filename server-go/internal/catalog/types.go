package catalog

// Catalog = an index of adult works (AV, 里番) browsed by sort / tag / person, separate from TMDb. Streams =
// places a work can be watched online. Both are provider registries (catalog.go); JSON shapes match
// server/src/catalog/types.ts.

type Kind string

const (
	AV     Kind = "av"
	Hentai Kind = "hentai"
)

type Ref struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Item struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Code         string   `json:"code,omitempty"`
	Subtitle     string   `json:"subtitle,omitempty"`
	Poster       *string  `json:"poster"`
	PosterCrop   string   `json:"posterCrop,omitempty"`
	PosterAspect float64  `json:"posterAspect,omitempty"`
	Landscape    *string  `json:"landscape,omitempty"`
	Rating       *float64 `json:"rating"`
	Votes        *int64   `json:"votes,omitempty"`
	Views        *int64   `json:"views,omitempty"`
	Date         *string  `json:"date"`
	Added        *string  `json:"added,omitempty"`
	Tags         []string `json:"tags"`
	People       []Ref    `json:"people,omitempty"`
	InLibrary    bool     `json:"inLibrary,omitempty"`
	Blurb        string   `json:"blurb,omitempty"`
}

type Fact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type Preview struct {
	Thumb string `json:"thumb"`
	Full  string `json:"full"`
}

type Storyboard struct {
	URL   string `json:"url"`
	Cols  int    `json:"cols"`
	Rows  int    `json:"rows"`
	Count int    `json:"count"`
}

type Detail struct {
	Item
	Overview      string            `json:"overview"`
	OriginalTitle string            `json:"originalTitle,omitempty"`
	Brand         string            `json:"brand,omitempty"`
	Facts         []Fact            `json:"facts"`
	Episodes      []Item            `json:"episodes"`
	Keyword       string            `json:"keyword"`
	Aliases       string            `json:"aliases,omitempty"`
	SourceURL     string            `json:"sourceUrl,omitempty"`
	SourceName    string            `json:"sourceName,omitempty"`
	Previews      []Preview         `json:"previews,omitempty"`
	Storyboard    *Storyboard       `json:"storyboard,omitempty"`
	Refs          map[string]string `json:"refs,omitempty"`
}

type Person struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Count   *int    `json:"count"`
	Latest  *string `json:"latest"`
	Poster  *string `json:"poster"`
	Aliases *string `json:"aliases,omitempty"`
}

type ListQuery struct {
	Sort, Tag, Person, Q, Since string
	Page, Size                  int
}

type Page[T any] struct {
	Items   []T  `json:"items"`
	Total   int  `json:"total"`
	Page    int  `json:"page"`
	HasMore bool `json:"hasMore"`
}

type HomeRow struct {
	ID    string            `json:"id"`
	Title string            `json:"title"`
	Query map[string]string `json:"query"`
	Items []Item            `json:"items"`
}

type Sort struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type TagCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Provider is one catalog. Persons is nil when the source has no person index.
type Provider struct {
	ID, Name         string
	Kind             Kind
	Note             string // where the data comes from, shown in the app
	Sorts            []Sort
	PersonSorts      []Sort // list sorts when filtered to one person (nil = Sorts)
	PersonIndexSorts []Sort
	TagFilter        bool // List understands Tag

	Home    func() ([]HomeRow, error)
	List    func(q ListQuery) (Page[Item], error)
	Item    func(id string) (*Detail, error) // nil, nil = not found
	Tags    func() ([]TagCount, error)
	Persons func(sort string, page int) (Page[Person], error)
}

// StreamSource is one way to watch a work: `emby` sources play through Emby in the app; web sources carry a
// ref the app sends to /v1/stream/{s}/resolve right before playing.
type StreamSource struct {
	Provider   string `json:"provider"`
	Label      string `json:"label"`
	Note       string `json:"note,omitempty"`
	EmbyID     string `json:"embyId,omitempty"`
	EmbyFolder bool   `json:"embyFolder,omitempty"`
	Ref        string `json:"ref,omitempty"`
}

type Resolved struct {
	URI     string            `json:"uri"`
	Headers map[string]string `json:"headers"`
	Title   string            `json:"title,omitempty"`
	Poster  *string           `json:"poster,omitempty"`
	Expires int64             `json:"expires,omitempty"`
}

type StreamProvider struct {
	ID, Name string
	Kinds    []Kind
	Slow     bool // fetches pages to find sources: not part of the detail response
	Find     func(d *Detail, kind Kind) ([]StreamSource, error)
	Resolve  func(ref string) (*Resolved, error)
}

func (s *StreamProvider) has(k Kind) bool {
	for _, x := range s.Kinds {
		if x == k {
			return true
		}
	}
	return false
}

func sp(s string) *string { return &s }

func spOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func ip(n int64) *int64 { return &n }

func ipOrNil(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

func fp(f float64) *float64 { return &f }

// facts drops empty values.
func facts(f ...Fact) []Fact {
	out := []Fact{}
	for _, x := range f {
		if x.Value != "" {
			out = append(out, x)
		}
	}
	return out
}

// fix makes slices non-nil so they encode as [] like the TS answers.
func fixItem(i *Item) {
	if i.Tags == nil {
		i.Tags = []string{}
	}
}

func fixItems(items []Item) []Item {
	if items == nil {
		return []Item{}
	}
	for k := range items {
		fixItem(&items[k])
	}
	return items
}

func fixDetail(d *Detail) {
	fixItem(&d.Item)
	if d.Facts == nil {
		d.Facts = []Fact{}
	}
	d.Episodes = fixItems(d.Episodes)
}

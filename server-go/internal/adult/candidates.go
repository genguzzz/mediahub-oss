package adult

import (
	"context"
	"errors"

	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
)

// Cand: a sukebei release offered for 换资源. Ep: the 里番 episode (0 = a batch; always 0 for AV). Best: the one
// pick (AV) or the catalog search (里番) would take.
type Cand struct {
	indexer.Row
	Ep   int
	Tags []string
	Best bool
}

// Candidates: other releases for an AV task (sukebei 真人 by its 番号) or a 里番 task (sukebei 动画 by its series,
// its episode first), ranked by the rules that picked the first one → (candidates, the task's episodes).
func Candidates(ctx context.Context, t *pipeline.Task) ([]Cand, []int, error) {
	if t.Meta.Str("kind") == "av" {
		code := first(t.Meta.Str("code"), AVCode(t.Title), AVCode(t.Name))
		if code == "" {
			return nil, nil, errors.New("这个任务没有番号，没法重新搜索")
		}
		cs, err := AVCandidates(ctx, code)
		return cs, []int{}, err
	}
	// the release title names the series the way sukebei does (the series key can be a catalog's Chinese name)
	series, rep, _ := releaseSeries(t.Title)
	series = first(series, t.Meta.Str("series"))
	if series == "" {
		return nil, nil, errors.New("这个任务没有系列名，没法重新搜索")
	}
	ep, ok := t.Meta.Int("ep")
	if !ok || ep <= 0 {
		ep = max(FileEp(t.Title), rep)
	}
	cs, err := HentaiCandidates(ctx, series, ep)
	return cs, tern(ep > 0, []int{ep}, []int{}), err
}

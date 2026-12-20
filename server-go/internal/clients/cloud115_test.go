package clients

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// pagedList serves a 115 offline list of n tasks, 30 per page, and records the pages read.
type pagedList struct {
	n     int
	pages []int
}

func (p *pagedList) RoundTrip(r *http.Request) (*http.Response, error) {
	body := map[string]any{"state": true, "sign": "s", "time": 1}
	if strings.Contains(r.URL.RawQuery, "task_lists") {
		r.ParseForm()
		page, _ := strconv.Atoi(r.PostForm.Get("page"))
		p.pages = append(p.pages, page)
		var tasks []map[string]any
		for i := (page - 1) * 30; i < page*30 && i < p.n; i++ {
			tasks = append(tasks, map[string]any{"info_hash": fmt.Sprintf("%040x", i)})
		}
		body["tasks"], body["page_count"] = tasks, (p.n+29)/30
	}
	b, _ := json.Marshal(body)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b))), Header: http.Header{}}, nil
}

func listWith(n int) (*Cloud115, *pagedList) {
	p := &pagedList{n: n}
	c := NewCloud115("UID=1_A1_2; CID=x", "")
	c.SetHTTPClient(&http.Client{Transport: p})
	return c, p
}

func TestTasksReadsOnlyTheFirstPagesWhenNothingIsMissing(t *testing.T) {
	c, p := listWith(300)
	if _, err := c.Tasks(context.Background(), 2, fmt.Sprintf("%040x", 5)); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(p.pages) != "[1 2]" {
		t.Errorf("pages read %v", p.pages)
	}
}

// 115 answers a hash it already has with 「任务已存在」; the task stays where it was first added.
func TestTasksPagesOnForAnOldResubmittedHash(t *testing.T) {
	c, p := listWith(300)
	old := fmt.Sprintf("%040X", 250)
	got, err := c.Tasks(context.Background(), 2, old)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[strings.ToLower(old)]; !ok || len(p.pages) != 9 {
		t.Errorf("found %v after pages %v", ok, p.pages)
	}
}

func TestTasksStopsAtTheLastPage(t *testing.T) {
	c, p := listWith(300)
	if _, err := c.Tasks(context.Background(), 2, strings.Repeat("f", 40)); err != nil {
		t.Fatal(err)
	}
	if len(p.pages) != 10 {
		t.Errorf("pages read %v", p.pages)
	}
}

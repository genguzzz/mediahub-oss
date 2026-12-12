package subscribe

import (
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
)

func TestSearchCannotRestoreDeletedSubscription(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := &Manager{d: Deps{St: st}}
	m.put(&Sub{ID: 1})
	stale := m.Get(1)
	if stale == nil {
		t.Fatal("subscription missing")
	}
	m.Delete(1)
	stale.State = "C"
	m.saveExisting(stale)
	if m.Get(1) != nil {
		t.Fatal("cancelled subscription restored")
	}
}

package config

import "testing"

// ADMIN_USERS, when set, decides who administers the site regardless of Emby's own flag.
func TestIsAdmin(t *testing.T) {
	c := &Config{}
	if !c.IsAdmin("a1", true) || c.IsAdmin("a1", false) {
		t.Fatal("without a list, Emby administrators are the admins")
	}
	c.AdminUsers = []string{"a1", "b2"}
	if !c.IsAdmin("A1", false) || !c.IsAdmin("b2", false) || c.IsAdmin("c3", true) {
		t.Fatal("with a list, exactly the listed users are admins")
	}
}

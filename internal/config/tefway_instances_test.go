package config

import "testing"

func TestParseTefwayInstancesRefusesAmbiguousOrIncompleteConfiguration(t *testing.T) {
	for _, bad := range []string{`not json`, `[{"id":"a","url":"http://x"}]`, `[{"id":"default","url":"http://x","admin_token":"t"}]`,
		`[{"id":"a","url":"http://x","admin_token":"t"},{"id":"a","url":"http://y","admin_token":"t"}]`, `[{"id":"A B","url":"http://x","admin_token":"t"}]`} {
		if _, err := parseTefwayInstances(bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	if got, err := parseTefwayInstances(`[{"id":"num-1","url":"https://wa1.internal","admin_token":"t"}]`); err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
}

package rag_test

import (
	"encoding/json"
	"testing"

	"github.com/szymonrychu/any-rag/internal/rag"
)

func TestPrincipalAllGroupsNeverDecodedFromJSON(t *testing.T) {
	var p rag.Principal
	if err := json.Unmarshal([]byte(`{"subject":"s","groups":["*"],"AllGroups":true,"all_groups":true}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.AllGroups || p.BypassACL() {
		t.Errorf("wire input set AllGroups: %+v", p)
	}
}

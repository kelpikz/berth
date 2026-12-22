package sysinfo

import "testing"

func TestParseDockerDF(t *testing.T) {
	raw := []byte(`{"Active":"2","Reclaimable":"410MB (52%)","Size":"780MB","TotalCount":"5","Type":"Images"}
{"Active":"2","Reclaimable":"0B (0%)","Size":"12MB","TotalCount":"2","Type":"Containers"}
{"Active":"0","Reclaimable":"320MB","Size":"320MB","TotalCount":"14","Type":"Build Cache"}`)

	items := ParseDockerDF(raw)
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}
	if items[0].Type != "Images" || items[0].Size != "780MB" || items[2].Type != "Build Cache" {
		t.Fatalf("unexpected items: %+v", items)
	}
}

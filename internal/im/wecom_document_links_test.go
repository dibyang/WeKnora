package im

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestWeComDocumentLinksRequireCitedRetrievedDocument(t *testing.T) {
	t.Setenv("WEKNORA_WECOM_DOCUMENT_ORIGIN", "http://weknora.example:18080")
	const kb = "eeea416e-45d8-4566-8b0c-994096adc4a6"
	const document = "344a9773-bb1d-47e7-9f56-34f402f81dfe"
	const chunk = "2c6a99dd-1339-4f16-b7fb-d69f15295d90"
	const otherChunk = "be83923a-aa8d-4066-8b02-d82f1f026f20"
	const citation = `<kb doc="指南" chunk_id="` + chunk + `" kb_id="` + kb + `" />`

	refs := types.References{
		{ID: chunk, KnowledgeID: document, KnowledgeBaseID: kb, KnowledgeTitle: "Java [编程]指南"},
		{ID: otherChunk, KnowledgeID: document, KnowledgeBaseID: kb, KnowledgeTitle: "Java [编程]指南"},
	}
	service := &Service{}
	ctx := context.Background()
	const reply = "找到了 Java 编程指南。"
	for _, tc := range []struct {
		name     string
		platform Platform
		answer   string
		wantLink bool
	}{
		{"matched citation", "wecom", reply + citation, true},
		{"duplicate citations", "wecom", reply + citation + citation, true},
		{"uncited search results", "wecom", reply, false},
		{"web requested instead", "wecom", `<web url="https://example.com" />`, false},
		{"unknown chunk", "wecom", strings.Replace(citation, chunk, document, 1), false},
		{"mismatched knowledge base", "wecom", strings.Replace(citation, kb, document, 1), false},
		{"other messaging platform", "feishu", reply + citation, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := service.appendWeComDocumentLinks(ctx, tc.platform, reply, tc.answer, refs)
			const marker = `- [Java \[编程\]指南](http://weknora.example:18080/platform/knowledge-bases/` + kb + `?knowledge_id=` + document + `)`
			if tc.wantLink && (strings.Count(result, marker) != 1 || !strings.HasPrefix(result, reply)) {
				t.Fatalf("expected one original-document link, got %q", result)
			}
			if !tc.wantLink && result != reply {
				t.Fatalf("expected unchanged reply, got %q", result)
			}
		})
	}
}

package im

import (
	"context"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

var wecomChunkAttribute = regexp.MustCompile(`\schunk_id="([^"]+)"`)
var wecomKnowledgeBaseAttribute = regexp.MustCompile(`\skb_id="([^"]+)"`)
var wecomLinkLabelEscaper = strings.NewReplacer("\\", "\\\\", "[", "\\[", "]", "\\]", "<", "&lt;", ">", "&gt;")

// appendWeComDocumentLinks resolves cited chunks to authenticated document pages.
// Retrieved documents alone are not citations and must not be linked here.
func (s *Service) appendWeComDocumentLinks(ctx context.Context, platform Platform, content, answer string, refs types.References) string {
	if platform != PlatformWeCom || len(refs) == 0 || !strings.Contains(answer, "<kb ") {
		return content
	}
	origin, err := url.Parse(strings.TrimSpace(os.Getenv("WEKNORA_WECOM_DOCUMENT_ORIGIN")))
	if err != nil || (origin.Scheme != "http" && origin.Scheme != "https") || origin.Hostname() == "" ||
		origin.User != nil || (origin.Path != "" && origin.Path != "/") || origin.RawQuery != "" || origin.Fragment != "" {
		return content
	}

	byChunk := make(map[string]*types.SearchResult, len(refs))
	byDocument := make(map[string]*types.SearchResult, len(refs))
	for _, ref := range refs {
		if ref == nil || uuid.Validate(ref.KnowledgeID) != nil || uuid.Validate(ref.KnowledgeBaseID) != nil {
			continue
		}
		byChunk[ref.ID] = ref
		byDocument[ref.KnowledgeID] = ref
	}

	var links []string
	seenDocuments := make(map[string]bool)
	for _, tag := range imCitationTagRe.FindAllString(answer, 24) {
		if !strings.HasPrefix(tag, "<kb ") {
			continue
		}
		chunk := wecomChunkAttribute.FindStringSubmatch(tag)
		kb := wecomKnowledgeBaseAttribute.FindStringSubmatch(tag)
		if len(chunk) != 2 || len(kb) != 2 || uuid.Validate(chunk[1]) != nil || uuid.Validate(kb[1]) != nil {
			continue
		}
		ref := byChunk[chunk[1]]
		if ref == nil && s.db != nil {
			// A merged result can cite one of its original chunks. Resolve it
			// only if the corresponding document was part of this answer's retrieval.
			var source struct {
				KnowledgeID string
			}
			if err := s.db.WithContext(ctx).Table("chunks").Select("knowledge_id").
				Where("id = ? AND knowledge_base_id = ? AND deleted_at IS NULL", chunk[1], kb[1]).
				Take(&source).Error; err == nil {
				ref = byDocument[source.KnowledgeID]
			}
		}
		if ref == nil || ref.KnowledgeBaseID != kb[1] || seenDocuments[ref.KnowledgeID] {
			continue
		}
		seenDocuments[ref.KnowledgeID] = true
		title := strings.Join(strings.Fields(ref.KnowledgeTitle), " ")
		if title == "" {
			title = "查看文档"
		}
		target := *origin
		target.Path = "/platform/knowledge-bases/" + ref.KnowledgeBaseID
		target.RawQuery = url.Values{"knowledge_id": {ref.KnowledgeID}}.Encode()
		links = append(links, "- ["+wecomLinkLabelEscaper.Replace(title)+"]("+target.String()+")")
		if len(links) == 5 {
			break
		}
	}
	if len(links) == 0 {
		return content
	}
	return strings.TrimSpace(content) + "\n\n原文\n" + strings.Join(links, "\n")
}

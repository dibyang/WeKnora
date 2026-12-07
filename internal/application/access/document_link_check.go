package access

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"gorm.io/gorm"
)

const documentLinkEvidenceFileEnv = "WEKNORA_DOCUMENT_LINK_EVIDENCE_FILE"

type DocumentLinkCheck struct {
	Status  string     `json:"status"`
	RetryAt *time.Time `json:"retry_at,omitempty"`
}

type documentLinkEvidence struct {
	ProxyOnly         bool      `json:"proxy_only"`
	CutoverStartedAt  time.Time `json:"cutover_started_at"`
	AllLinksInvalidAt time.Time `json:"all_links_invalid_at"`
}

// readDocumentLinkEvidence reads an operator-controlled, read-only file.
// Current storage settings alone cannot establish coverage of historical links.
// An entry for an earlier attempt must never authorize a later cutover.
func readDocumentLinkEvidence(id string, started time.Time) (documentLinkEvidence, bool) {
	path := os.Getenv(documentLinkEvidenceFileEnv)
	if path == "" || started.IsZero() {
		return documentLinkEvidence{}, false
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return documentLinkEvidence{}, false
	}
	var records map[string]documentLinkEvidence
	if json.Unmarshal(content, &records) != nil {
		return documentLinkEvidence{}, false
	}
	evidence, ok := records[id]
	if !ok {
		return documentLinkEvidence{}, false
	}
	if evidence.ProxyOnly {
		// The deployment guarantees that current and historical links can
		// only be served through the application's link guard.
		return evidence, evidence.CutoverStartedAt.IsZero() && evidence.AllLinksInvalidAt.IsZero()
	}
	return evidence, evidence.CutoverStartedAt.Equal(started) && !evidence.AllLinksInvalidAt.IsZero()
}

// CheckLibraryLinks advances a committed preparation only when server-side
// evidence covers all old links. The existing library lock serializes this
// transition against editing or cancelling the saved preparation.
func (s *DocumentAccessStore) CheckLibraryLinks(ctx context.Context, id string) (DocumentLibrarySettings, error) {
	var settings DocumentLibrarySettings
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		caller, err := documentLibrary(ctx, tx, id, true)
		if err != nil {
			return err
		}
		settings, err = loadDocumentLibrarySettings(tx, id)
		if err != nil || settings.State != DocumentPolicyPreparing {
			return err
		}

		evidence, ok := readDocumentLinkEvidence(id, *settings.CutoverStartedAt)
		now := time.Now().UTC()
		if !ok {
			settings.LinkCheck = &DocumentLinkCheck{Status: "needs_ops"}
			return nil
		}
		if !evidence.ProxyOnly && now.Before(evidence.AllLinksInvalidAt) {
			retryAt := evidence.AllLinksInvalidAt.UTC()
			settings.LinkCheck = &DocumentLinkCheck{Status: "waiting", RetryAt: &retryAt}
			return nil
		}

		before := settings
		before.LinkCheck = &DocumentLinkCheck{Status: "verified"}
		if err := tx.Model(&DocumentPolicy{}).Where("knowledge_base_id = ?", id).
			Updates(map[string]any{"state": DocumentPolicyRestricted, "changed_at": now}).Error; err != nil {
			return err
		}
		settings.State = DocumentPolicyRestricted
		settings.CutoverStartedAt = nil
		return documentAudit(tx, caller, "knowledge_base", id, before, settings)
	})
	return settings, err
}

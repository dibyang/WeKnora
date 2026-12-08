package access

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

const documentLinkEvidenceFileEnv = "WEKNORA_DOCUMENT_LINK_EVIDENCE_FILE"

// Set only after verifying that URLs issued by WeKnora for local files lead to
// an app endpoint that checks document access. Retire any unguarded Web origin
// that used to serve those URLs first. Host shares have their own access rules.
const documentLocalAppLinksOnlyEnv = "WEKNORA_DOCUMENT_LOCAL_APP_LINKS_ONLY"

var ErrDocumentLinksUnverified = errors.New("old file links could not be verified")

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

// localDocumentCutoverReady checks the deployment claim against persisted
// storage history. Include soft-deleted storage and resources so today's
// provider selection cannot hide an earlier external link issuer.
func localDocumentCutoverReady(db *gorm.DB, tenantID uint64, id string) (bool, error) {
	if os.Getenv("STORAGE_TYPE") != "local" {
		return false, nil
	}
	var kb types.KnowledgeBase
	err := db.Select("id", "created_at", "storage_backend_id", "storage_provider_config").
		Where("id = ? AND tenant_id = ?", id, tenantID).Take(&kb).Error
	if err != nil {
		return false, err
	}
	if kb.StorageProviderConfig != nil && kb.StorageProviderConfig.Provider != "" &&
		kb.StorageProviderConfig.Provider != "local" {
		return false, nil
	}
	history := db.Table("storage_backends").Where(
		"tenant_id = ? AND provider = ? AND source = ? AND created_at <= ? AND deleted_at IS NULL",
		tenantID, "local", types.StorageBackendSourceEnv, kb.CreatedAt)
	var localHistory int64
	if err := history.Count(&localHistory).Error; err != nil || localHistory == 0 {
		return false, err
	}
	if kb.StorageBackendID != nil {
		var active int64
		err := db.Table("storage_backends").
			Where("id = ? AND tenant_id = ? AND provider = ? AND status = ? AND deleted_at IS NULL",
				*kb.StorageBackendID, tenantID, "local", types.StorageBackendStatusActive).Count(&active).Error
		if err != nil || active == 0 {
			return false, err
		}
	}
	var unverified bool
	err = db.Raw(`SELECT
		EXISTS (SELECT 1 FROM storage_backends WHERE tenant_id = ? AND (provider IS NULL OR provider <> 'local'))
		OR EXISTS (SELECT 1 FROM resources WHERE tenant_id = ? AND (provider IS NULL OR provider <> 'local'))
		OR EXISTS (
			SELECT 1 FROM knowledges AS k
			WHERE k.tenant_id = ? AND k.knowledge_base_id = ? AND k.deleted_at IS NULL
			AND COALESCE(k.file_path, '') <> ''
			AND NOT EXISTS (
				SELECT 1 FROM resource_bindings AS rb JOIN resources AS r
				ON r.id = rb.resource_id AND r.tenant_id = rb.tenant_id
				WHERE rb.tenant_id = k.tenant_id AND rb.owner_id = k.id AND rb.owner_type = 'knowledge'
				AND rb.relation = 'source_file' AND r.deleted_at IS NULL AND r.provider = 'local'
				AND k.file_path = 'resource://' || r.handle
			)
		)`, tenantID, tenantID, tenantID, id).Scan(&unverified).Error
	return !unverified && err == nil, err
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
		if !ok && os.Getenv(documentLocalAppLinksOnlyEnv) == "true" {
			ready, err := localDocumentCutoverReady(tx, caller.TenantID, id)
			if err != nil {
				return err
			}
			if ready {
				evidence, ok = documentLinkEvidence{ProxyOnly: true}, true
			}
		}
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

package access

import (
	"context"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// FileRequiresDocumentAccess is used by link generation and generic file routes,
// which have no authorized knowledge-base scope. Check both registered bindings
// and legacy original-file locators.
func (s *DocumentAccessStore) FileRequiresDocumentAccess(ctx context.Context, reference, physical string) (bool, error) {
	if reference == "" && physical == "" {
		return false, nil
	}
	var count int64
	err := s.documentFileScopes(ctx, reference, physical).Count(&count).Error
	return count > 0, err
}

func (s *DocumentAccessStore) documentFileScopes(ctx context.Context, reference, physical string) *gorm.DB {
	locators := []string{reference, physical}
	attachments := s.db.WithContext(ctx).Table("resource_bindings AS rb").
		Select("rb.owner_id").
		Joins("JOIN resources AS r ON r.id = rb.resource_id AND r.tenant_id = rb.tenant_id").
		Where("rb.owner_type = ? AND r.deleted_at IS NULL", types.ResourceOwnerKnowledge)
	if handle, ok := types.ParseResourcePath(reference); ok {
		attachments = attachments.Where("(r.handle = ? OR r.physical_path IN ?)", handle, locators)
	} else {
		attachments = attachments.Where("r.physical_path IN ?", locators)
	}
	return s.db.WithContext(ctx).Table("knowledges AS k").
		Joins("JOIN kb_document_policies AS p ON p.knowledge_base_id = k.knowledge_base_id").
		Where("k.deleted_at IS NULL AND (k.file_path IN ? OR k.id IN (?))", locators, attachments)
}

func authorizeDocumentFile(ctx context.Context, reference, physical string, operation DocumentOperation) (bool, error) {
	store := DocumentStore(ctx)
	if store == nil {
		return false, nil
	}
	var scopes []struct {
		KnowledgeBaseID string
		TenantID        uint64
	}
	if err := store.documentFileScopes(ctx, reference, physical).
		Distinct("k.knowledge_base_id", "k.tenant_id").Scan(&scopes).Error; err != nil {
		return false, err
	}
	scopedOriginal := operation == GetOriginalDocument && len(scopes) > 0
	caller := types.CallerFromContext(ctx)
	for _, scope := range scopes {
		role, restricted, err := DocumentPermission(ctx, caller, scope.KnowledgeBaseID, scope.TenantID, operation)
		if err != nil {
			return false, err
		}
		if restricted && !role.IsValid() {
			return false, ErrForbidden
		}
		// A preparing policy still follows the existing original-file rules.
		scopedOriginal = scopedOriginal && restricted
	}
	return scopedOriginal, nil
}

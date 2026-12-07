package access

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

type DocumentOperation uint8

const (
	ViewDocument DocumentOperation = iota + 1
	EditDocument
	GetOriginalDocument
	ManageDocuments
)

const (
	DocumentPolicyPreparing  = "preparing"
	DocumentPolicyRestricted = "restricted"
)

type DocumentAccessStore struct {
	db *gorm.DB
}

func NewDocumentAccessStore(db *gorm.DB) *DocumentAccessStore {
	if db == nil {
		return nil
	}
	return &DocumentAccessStore{db: db}
}

type documentStoreKey struct{}
type documentOperationKey struct{}
type questionRetrievalKey struct{}

func WithDocumentAccess(ctx context.Context, store *DocumentAccessStore) context.Context {
	return context.WithValue(ctx, documentStoreKey{}, store)
}

func DocumentStore(ctx context.Context) *DocumentAccessStore {
	store, _ := ctx.Value(documentStoreKey{}).(*DocumentAccessStore)
	return store
}

func WithDocumentOperation(ctx context.Context, operation DocumentOperation) context.Context {
	return context.WithValue(ctx, documentOperationKey{}, operation)
}

// WithQuestionRetrieval preserves the existing Q&A read scope while keeping
// document write and file operations subject to the workspace policy.
func WithQuestionRetrieval(ctx context.Context) context.Context {
	return context.WithValue(ctx, questionRetrievalKey{}, true)
}

func IsDocumentBrowse(ctx context.Context) bool {
	return DocumentStore(ctx) != nil && ctx.Value(questionRetrievalKey{}) != true
}

func documentOperation(ctx context.Context, required types.OrgMemberRole) DocumentOperation {
	if operation, ok := ctx.Value(documentOperationKey{}).(DocumentOperation); ok {
		return operation
	}
	switch required {
	case types.OrgRoleViewer:
		return ViewDocument
	case types.OrgRoleEditor:
		return EditDocument
	case types.OrgRoleAdmin:
		return ManageDocuments
	default:
		return 0
	}
}

type DocumentGroup struct {
	ID        string    `json:"id"`
	TenantID  uint64    `json:"-"`
	Name      string    `json:"name"`
	CreatedBy string    `json:"-"`
	CreatedAt time.Time `json:"-"`
	UpdatedAt time.Time `json:"-"`
}

func (DocumentGroup) TableName() string { return "kb_document_groups" }

type documentGroupMember struct {
	GroupID      string `gorm:"primaryKey"`
	MembershipID uint64 `gorm:"primaryKey"`
}

func (documentGroupMember) TableName() string { return "kb_document_group_members" }

// DocumentGrantRole is a library-local role. Sharing and workspace roles keep
// their own permission ladders.
type DocumentGrantRole string

const (
	DocumentGrantViewer         DocumentGrantRole = "viewer"
	DocumentGrantEditor         DocumentGrantRole = "editor"
	DocumentGrantEditorDownload DocumentGrantRole = "editor_download"
)

func (r DocumentGrantRole) valid() bool {
	return r == DocumentGrantViewer || r == DocumentGrantEditor || r == DocumentGrantEditorDownload
}

type DocumentGrant struct {
	KnowledgeBaseID string            `json:"-" gorm:"primaryKey"`
	GroupID         string            `json:"group_id" gorm:"primaryKey"`
	Role            DocumentGrantRole `json:"role"`
}

func (DocumentGrant) TableName() string { return "kb_document_grants" }

type DocumentPolicy struct {
	KnowledgeBaseID string    `json:"-" gorm:"primaryKey"`
	State           string    `json:"state"`
	ChangedAt       time.Time `json:"changed_at"`
}

func (DocumentPolicy) TableName() string { return "kb_document_policies" }

func (s *DocumentAccessStore) State(ctx context.Context, kbID string) (DocumentPolicy, error) {
	var policy DocumentPolicy
	result := s.db.WithContext(ctx).Where("knowledge_base_id = ?", kbID).Limit(1).Find(&policy)
	return policy, result.Error
}

// DocumentPermission returns a decision only for restricted libraries. API keys
// continue to use their independent capability and KB allow-list checks.
func DocumentPermission(ctx context.Context, caller types.Caller, kbID string, owner uint64, op DocumentOperation) (types.OrgMemberRole, bool, error) {
	store := DocumentStore(ctx)
	if store == nil {
		return "", false, nil
	}
	if op == ViewDocument && ctx.Value(questionRetrievalKey{}) == true {
		return "", false, nil
	}
	if _, isKey := types.TenantAPIKeyScopeFromContext(ctx); isKey {
		return "", false, nil
	}
	policy, err := store.State(ctx, kbID)
	if err != nil {
		return "", true, err
	}
	if policy.State != DocumentPolicyRestricted {
		return "", false, nil
	}
	if caller.TenantID == 0 || caller.TenantID != owner || caller.UserID == "" || types.IsSyntheticUserID(caller.UserID) {
		return "", true, nil
	}
	if op < ViewDocument || op > ManageDocuments {
		return "", true, nil
	}

	// Use the current membership row, including its identity. Rejoining after a
	// removal creates a different row and cannot revive former group grants.
	var member types.TenantMember
	result := store.db.WithContext(ctx).
		Where("tenant_id = ? AND user_id = ? AND status = ?", owner, caller.UserID, types.TenantMemberStatusActive).
		Limit(1).Find(&member)
	if result.Error != nil || member.ID == 0 {
		return "", true, result.Error
	}
	if member.Role.HasPermission(types.TenantRoleAdmin) {
		return types.OrgRoleAdmin, true, nil
	}
	if op == ManageDocuments {
		return "", true, nil
	}
	var roles []DocumentGrantRole
	err = store.db.WithContext(ctx).Table("kb_document_grants AS grant_row").
		Joins("JOIN kb_document_groups AS grp ON grp.id = grant_row.group_id AND grp.tenant_id = ?", owner).
		Joins("JOIN kb_document_group_members AS gm ON gm.group_id = grp.id AND gm.membership_id = ?", member.ID).
		Where("grant_row.knowledge_base_id = ?", kbID).Distinct().Pluck("grant_row.role", &roles).Error
	if err != nil {
		return "", true, err
	}
	permission := types.OrgMemberRole("")
	for _, role := range roles {
		switch role {
		case DocumentGrantEditorDownload:
			return types.OrgRoleEditor, true, nil
		case DocumentGrantEditor:
			if op != GetOriginalDocument {
				permission = types.OrgRoleEditor
			}
		case DocumentGrantViewer:
			if op == ViewDocument && permission == "" {
				permission = types.OrgRoleViewer
			}
		}
	}
	return permission, true, nil
}

func DocumentVisible(ctx context.Context, kbID string, tenantID uint64) bool {
	permission, restricted, err := DocumentPermission(ctx, types.CallerFromContext(ctx), kbID, tenantID, ViewDocument)
	return err == nil && (!restricted || permission.IsValid())
}

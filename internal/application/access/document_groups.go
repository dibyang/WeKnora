package access

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrInvalidDocumentAccess = errors.New("invalid document access settings")
var ErrDocumentAccessModeChanged = errors.New("the document access mode changed; reopen settings and try again")

type DocumentGroupSettings struct {
	DocumentGroup
	Users []string `json:"user_ids"`
}

type DocumentLibraryUpdate struct {
	State         string          `json:"state"`
	Grants        []DocumentGrant `json:"grants"`
	ExpectedState string          `json:"expected_state,omitempty"`
}

type DocumentLibrarySettings struct {
	DocumentLibraryUpdate
	CutoverStartedAt *time.Time         `json:"cutover_started_at,omitempty"`
	LinkCheck        *DocumentLinkCheck `json:"link_check,omitempty"`
}

func documentAccessAdmin(ctx context.Context, db *gorm.DB) (types.Caller, error) {
	caller := types.CallerFromContext(ctx)
	if caller.TenantID == 0 || caller.UserID == "" || types.IsSyntheticUserID(caller.UserID) {
		return caller, ErrForbidden
	}
	if _, key := types.TenantAPIKeyScopeFromContext(ctx); key {
		return caller, ErrForbidden
	}
	var member types.TenantMember
	result := db.Where("tenant_id = ? AND user_id = ? AND status = ?", caller.TenantID, caller.UserID, types.TenantMemberStatusActive).
		Limit(1).Find(&member)
	if result.Error != nil {
		return caller, result.Error
	}
	if member.ID == 0 || !member.Role.HasPermission(types.TenantRoleAdmin) {
		return caller, ErrForbidden
	}
	caller.Role = member.Role
	return caller, nil
}

func (s *DocumentAccessStore) Groups(ctx context.Context) ([]DocumentGroupSettings, error) {
	db := s.db.WithContext(ctx)
	caller, err := documentAccessAdmin(ctx, db)
	if err != nil {
		return nil, err
	}
	var groups []DocumentGroup
	if err = db.Where("tenant_id = ?", caller.TenantID).Order("name").Find(&groups).Error; err != nil {
		return nil, err
	}
	var members []struct{ GroupID, UserID string }
	err = db.Table("kb_document_group_members AS gm").Select("gm.group_id, tm.user_id").
		Joins("JOIN tenant_members AS tm ON tm.id = gm.membership_id AND tm.deleted_at IS NULL").
		Joins("JOIN kb_document_groups AS grp ON grp.id = gm.group_id AND grp.tenant_id = tm.tenant_id").
		Where("grp.tenant_id = ? AND tm.status = ?", caller.TenantID, types.TenantMemberStatusActive).
		Order("tm.user_id").Scan(&members).Error
	if err != nil {
		return nil, err
	}
	users := make(map[string][]string, len(groups))
	for _, member := range members {
		users[member.GroupID] = append(users[member.GroupID], member.UserID)
	}
	settings := make([]DocumentGroupSettings, 0, len(groups))
	for _, group := range groups {
		settings = append(settings, DocumentGroupSettings{group, append([]string{}, users[group.ID]...)})
	}
	return settings, nil
}

func (s *DocumentAccessStore) SaveGroup(ctx context.Context, id string, input DocumentGroupSettings) (DocumentGroupSettings, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || utf8.RuneCountInString(input.Name) > 120 {
		return DocumentGroupSettings{}, ErrInvalidDocumentAccess
	}
	slices.Sort(input.Users)
	input.Users = slices.Compact(input.Users)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		caller, err := documentAccessAdmin(ctx, tx)
		if err != nil {
			return err
		}
		before := DocumentGroupSettings{}
		var group DocumentGroup
		if id != "" {
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ? AND tenant_id = ?", id, caller.TenantID).Take(&group).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrNotFound
				}
				return err
			}
			before, err = documentGroupSnapshot(tx, group)
			if err != nil {
				return err
			}
			group.Name = input.Name
		} else {
			group = DocumentGroup{ID: uuid.NewString(), TenantID: caller.TenantID, CreatedBy: caller.UserID, Name: input.Name}
		}
		var members []types.TenantMember
		if len(input.Users) > 0 {
			if err := tx.Where("tenant_id = ? AND user_id IN ? AND status = ?", caller.TenantID, input.Users, types.TenantMemberStatusActive).
				Find(&members).Error; err != nil {
				return err
			}
			if len(members) != len(input.Users) {
				return ErrInvalidDocumentAccess
			}
		}
		if err := tx.Save(&group).Error; err != nil {
			return err
		}
		if err := tx.Where("group_id = ?", group.ID).Delete(&documentGroupMember{}).Error; err != nil {
			return err
		}
		for _, member := range members {
			if err := tx.Create(&documentGroupMember{GroupID: group.ID, MembershipID: member.ID}).Error; err != nil {
				return err
			}
		}
		input.DocumentGroup = group
		return documentAudit(tx, caller, "document_group", group.ID, before, input)
	})
	return input, err
}

func (s *DocumentAccessStore) DeleteGroup(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		caller, err := documentAccessAdmin(ctx, tx)
		if err != nil {
			return err
		}
		var old DocumentGroup
		err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND tenant_id = ?", id, caller.TenantID).Take(&old).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		before, err := documentGroupSnapshot(tx, old)
		if err != nil {
			return err
		}
		if err := tx.Where("group_id = ?", id).Delete(&DocumentGrant{}).Error; err != nil {
			return err
		}
		if err := tx.Where("group_id = ?", id).Delete(&documentGroupMember{}).Error; err != nil {
			return err
		}
		if err := tx.Delete(&old).Error; err != nil {
			return err
		}
		return documentAudit(tx, caller, "document_group", id, before, nil)
	})
}

func documentGroupSnapshot(db *gorm.DB, group DocumentGroup) (DocumentGroupSettings, error) {
	snapshot := DocumentGroupSettings{DocumentGroup: group, Users: []string{}}
	err := db.Table("kb_document_group_members AS gm").
		Joins("JOIN tenant_members AS tm ON tm.id = gm.membership_id AND tm.deleted_at IS NULL").
		Where("gm.group_id = ? AND tm.status = ?", group.ID, types.TenantMemberStatusActive).
		Order("tm.user_id").Pluck("tm.user_id", &snapshot.Users).Error
	return snapshot, err
}

func documentLibrary(ctx context.Context, db *gorm.DB, id string, lock bool) (types.Caller, error) {
	caller, err := documentAccessAdmin(ctx, db)
	if err != nil {
		return caller, err
	}
	var kb types.KnowledgeBase
	query := db.Session(&gorm.Session{}).Select("id", "tenant_id", "type").Where("id = ? AND tenant_id = ?", id, caller.TenantID)
	if lock {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = query.Take(&kb).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && kb.Type != types.KnowledgeBaseTypeDocument) {
		return caller, ErrNotFound
	}
	return caller, err
}

func (s *DocumentAccessStore) LibrarySettings(ctx context.Context, id string) (DocumentLibrarySettings, error) {
	db := s.db.WithContext(ctx)
	if _, err := documentLibrary(ctx, db, id, false); err != nil {
		return DocumentLibrarySettings{}, err
	}
	return loadDocumentLibrarySettings(db, id)
}

func loadDocumentLibrarySettings(db *gorm.DB, id string) (DocumentLibrarySettings, error) {
	settings := DocumentLibrarySettings{DocumentLibraryUpdate: DocumentLibraryUpdate{State: "space", Grants: []DocumentGrant{}}}
	var policy DocumentPolicy
	err := db.Where("knowledge_base_id = ?", id).Limit(1).Find(&policy).Error
	if err != nil {
		return settings, err
	}
	if policy.State != "" {
		settings.State = policy.State
	}
	if policy.State == DocumentPolicyPreparing {
		settings.CutoverStartedAt = &policy.ChangedAt
	}
	err = db.Where("knowledge_base_id = ?", id).Order("group_id").Find(&settings.Grants).Error
	return settings, err
}

func (s *DocumentAccessStore) SaveLibrary(ctx context.Context, id string, input DocumentLibraryUpdate) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		caller, err := documentLibrary(ctx, tx, id, true)
		if err != nil {
			return err
		}
		old, err := loadDocumentLibrarySettings(tx, id)
		if err != nil {
			return err
		}
		if input.ExpectedState != "" && input.ExpectedState != old.State {
			return ErrDocumentAccessModeChanged
		}
		switch input.State {
		case "space", DocumentPolicyPreparing:
			if old.State == DocumentPolicyRestricted && input.State == DocumentPolicyPreparing {
				return ErrInvalidDocumentAccess
			}
		case DocumentPolicyRestricted:
			if old.State != DocumentPolicyRestricted {
				return ErrInvalidDocumentAccess
			}
		default:
			return ErrInvalidDocumentAccess
		}
		changedAt := time.Now().UTC().Truncate(time.Microsecond)
		if input.State == DocumentPolicyPreparing && os.Getenv(documentLocalAppLinksOnlyEnv) == "true" {
			ready, err := localDocumentCutoverReady(tx, caller.TenantID, id)
			if err != nil {
				return err
			}
			if !ready {
				return ErrDocumentLinksUnverified
			}
			// The app's file endpoints check the current policy on every
			// request. Persist the policy and its grants in the same commit.
			input.State = DocumentPolicyRestricted
		}
		seen := make(map[string]bool, len(input.Grants))
		for _, grant := range input.Grants {
			if seen[grant.GroupID] || !grant.Role.valid() {
				return ErrInvalidDocumentAccess
			}
			var count int64
			if err := tx.Model(&DocumentGroup{}).Where("id = ? AND tenant_id = ?", grant.GroupID, caller.TenantID).Count(&count).Error; err != nil {
				return err
			}
			if count != 1 {
				return ErrInvalidDocumentAccess
			}
			seen[grant.GroupID] = true
		}
		if input.State == "space" {
			if err := tx.Where("knowledge_base_id = ?", id).Delete(&DocumentPolicy{}).Error; err != nil {
				return err
			}
		} else if old.State != input.State {
			updated := DocumentPolicy{KnowledgeBaseID: id, State: input.State, ChangedAt: changedAt}
			if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&updated).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("knowledge_base_id = ?", id).Delete(&DocumentGrant{}).Error; err != nil {
			return err
		}
		for _, grant := range input.Grants {
			grant.KnowledgeBaseID = id
			if err := tx.Create(&grant).Error; err != nil {
				return err
			}
		}
		return documentAudit(tx, caller, "knowledge_base", id, old, input)
	})
}

func documentAudit(tx *gorm.DB, caller types.Caller, target, targetID string, before, after any) error {
	details, err := json.Marshal(map[string]any{"before": before, "after": after})
	if err != nil {
		return err
	}
	entry := types.AuditLog{
		TenantID: caller.TenantID, ActorUserID: caller.UserID, ActorRole: string(caller.Role),
		Action: "document_access.changed", TargetType: target, TargetID: targetID, Details: types.JSON(details),
	}
	if target == "knowledge_base" {
		entry.ScopeType, entry.ScopeID = target, targetID
	}
	return tx.Create(&entry).Error
}

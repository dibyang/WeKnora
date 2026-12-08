package access

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestDocumentAccessStore(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "access.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(
		&types.TenantMember{}, &types.KnowledgeBase{}, &types.Knowledge{}, &types.AuditLog{},
		&types.StoredResource{}, &types.ResourceBinding{}, &types.StorageBackend{},
		&DocumentGroup{}, &documentGroupMember{}, &DocumentPolicy{}, &DocumentGrant{},
	))
	admin := types.Caller{UserID: "admin", TenantID: 1, Role: types.TenantRoleAdmin}
	reader := types.Caller{UserID: "member", TenantID: 1, Role: types.TenantRoleViewer}
	member := types.TenantMember{UserID: reader.UserID, TenantID: reader.TenantID, Role: reader.Role}
	require.NoError(t, db.Create(&types.TenantMember{UserID: admin.UserID, TenantID: admin.TenantID, Role: admin.Role}).Error)
	require.NoError(t, db.Create(&member).Error)
	store := NewDocumentAccessStore(db)
	withStore := WithDocumentAccess(context.Background(), store)
	adminCtx := types.WithCaller(withStore, admin)
	readerCtx := types.WithCaller(withStore, reader)
	file := &types.Knowledge{ID: "file-local", TenantID: 1, KnowledgeBaseID: "editable", FilePath: "local://1/files/test.md"}

	libraries := make([]*types.KnowledgeBase, 0, 3)
	for _, id := range []string{"editable", "readonly", "hidden"} {
		kb := &types.KnowledgeBase{ID: id, TenantID: 1, Type: types.KnowledgeBaseTypeDocument, Name: id}
		require.NoError(t, db.Create(kb).Error)
		libraries = append(libraries, kb)
	}
	require.NoError(t, db.Create(file).Error)
	blocked, err := store.FileRequiresDocumentAccess(readerCtx, file.FilePath, file.FilePath)
	require.NoError(t, err)
	require.False(t, blocked)
	group, err := store.SaveGroup(adminCtx, "", DocumentGroupSettings{
		DocumentGroup: DocumentGroup{Name: "Flexible project"},
		Users:         []string{reader.UserID},
	})
	require.NoError(t, err)
	require.NotEmpty(t, group.ID)
	groups, err := store.Groups(adminCtx)
	require.NoError(t, err)
	require.Len(t, groups, 1)
	require.Equal(t, []string{reader.UserID}, groups[0].Users)
	_, err = store.Groups(readerCtx)
	require.ErrorIs(t, err, ErrForbidden)

	t.Run("instant activation is atomic and needs verified local provenance", func(t *testing.T) {
		t.Setenv(documentLocalAppLinksOnlyEnv, "true")
		t.Setenv(documentLinkEvidenceFileEnv, "")
		t.Setenv("STORAGE_TYPE", "local")
		local := types.StorageBackend{TenantID: 1, Name: "Local", Provider: "local", Source: types.StorageBackendSourceEnv}
		require.NoError(t, db.Create(&local).Error)
		for _, id := range []string{"local-ready", "unknown-file", "previous-external-storage"} {
			kb := types.KnowledgeBase{ID: id, Name: id, TenantID: 1, Type: types.KnowledgeBaseTypeDocument, StorageBackendID: &local.ID}
			require.NoError(t, db.Create(&kb).Error)
		}
		grants := []DocumentGrant{{GroupID: group.ID, Role: DocumentGrantEditor}}
		enable := DocumentLibraryUpdate{State: DocumentPolicyPreparing, Grants: grants}
		require.NoError(t, store.SaveLibrary(adminCtx, "local-ready", enable))
		settings, err := store.LibrarySettings(adminCtx, "local-ready")
		require.NoError(t, err)
		require.Equal(t, DocumentPolicyRestricted, settings.State)
		require.Nil(t, settings.CutoverStartedAt)
		require.Len(t, settings.Grants, 1)

		require.NoError(t, db.Create(&types.Knowledge{
			ID: "unbound", TenantID: 1, KnowledgeBaseID: "unknown-file", FilePath: "resource://unbound",
		}).Error)
		require.ErrorIs(t, store.SaveLibrary(adminCtx, "unknown-file", enable), ErrDocumentLinksUnverified)
		settings, err = store.LibrarySettings(adminCtx, "unknown-file")
		require.NoError(t, err)
		require.Equal(t, "space", settings.State)
		require.Empty(t, settings.Grants)

		original := []DocumentGrant{{GroupID: group.ID, Role: DocumentGrantViewer}}
		require.NoError(t, store.SaveLibrary(adminCtx, "previous-external-storage", DocumentLibraryUpdate{
			State: "space", Grants: original,
		}))
		external := types.StorageBackend{TenantID: 1, Name: "Historical storage", Provider: "s3"}
		require.NoError(t, db.Create(&external).Error)
		require.NoError(t, db.Delete(&external).Error)
		require.ErrorIs(t, store.SaveLibrary(adminCtx, "previous-external-storage", enable), ErrDocumentLinksUnverified)
		settings, err = store.LibrarySettings(adminCtx, "previous-external-storage")
		require.NoError(t, err)
		require.Equal(t, "space", settings.State)
		require.Len(t, settings.Grants, 1)
		require.Equal(t, DocumentGrantViewer, settings.Grants[0].Role)
	})

	evidencePath := filepath.Join(t.TempDir(), "document-links.json")
	t.Setenv(documentLinkEvidenceFileEnv, evidencePath)
	writeEvidence := func(id string, evidence documentLinkEvidence) {
		content, err := json.Marshal(map[string]documentLinkEvidence{id: evidence})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(evidencePath, content, 0600))
	}
	for i, kb := range libraries {
		var grants []DocumentGrant
		if i == 0 {
			grants = append(grants, DocumentGrant{GroupID: group.ID, Role: DocumentGrantEditor})
		}
		if i == 1 {
			grants = append(grants, DocumentGrant{GroupID: group.ID, Role: DocumentGrantViewer})
		}
		require.NoError(t, store.SaveLibrary(adminCtx, kb.ID, DocumentLibraryUpdate{State: DocumentPolicyPreparing, Grants: grants}))
		require.ErrorIs(t, store.SaveLibrary(adminCtx, kb.ID, DocumentLibraryUpdate{State: DocumentPolicyRestricted, Grants: grants}), ErrInvalidDocumentAccess)
		if i == 0 {
			current, err := store.CheckLibraryLinks(adminCtx, kb.ID)
			require.NoError(t, err)
			require.Equal(t, DocumentPolicyPreparing, current.State)
			require.Equal(t, "needs_ops", current.LinkCheck.Status)
			require.NotNil(t, current.CutoverStartedAt)
			started := *current.CutoverStartedAt
			writeEvidence(kb.ID, documentLinkEvidence{CutoverStartedAt: started.Add(-time.Second), AllLinksInvalidAt: started})
			stale, err := store.CheckLibraryLinks(adminCtx, kb.ID)
			require.NoError(t, err)
			require.Equal(t, "needs_ops", stale.LinkCheck.Status)
			expiry := started.Add(time.Hour)
			writeEvidence(kb.ID, documentLinkEvidence{CutoverStartedAt: started, AllLinksInvalidAt: expiry})
			waiting, err := store.CheckLibraryLinks(adminCtx, kb.ID)
			require.NoError(t, err)
			require.Equal(t, DocumentPolicyPreparing, waiting.State)
			require.Equal(t, "waiting", waiting.LinkCheck.Status)
			require.True(t, waiting.LinkCheck.RetryAt.Equal(expiry))
			writeEvidence(kb.ID, documentLinkEvidence{CutoverStartedAt: started, AllLinksInvalidAt: time.Now().UTC().Add(-time.Second)})
		} else {
			writeEvidence(kb.ID, documentLinkEvidence{ProxyOnly: true})
		}
		_, err = store.CheckLibraryLinks(readerCtx, kb.ID)
		require.ErrorIs(t, err, ErrForbidden)
		restricted, err := store.CheckLibraryLinks(adminCtx, kb.ID)
		require.NoError(t, err)
		require.Equal(t, DocumentPolicyRestricted, restricted.State)
		require.Nil(t, restricted.LinkCheck)
	}
	blocked, err = store.FileRequiresDocumentAccess(readerCtx, file.FilePath, file.FilePath)
	require.NoError(t, err)
	require.True(t, blocked)
	// The same source can still contribute to an answer. The question scope
	// cannot be used to acquire an original-file or edit grant.
	questionCtx := WithQuestionRetrieval(readerCtx)
	_, err = ResolveKB(questionCtx, KBRequest{Caller: reader}, libraries[2], types.OrgRoleViewer, nil, nil)
	require.NoError(t, err)
	_, err = ResolveKB(questionCtx, KBRequest{Caller: reader}, libraries[2], types.OrgRoleEditor, nil, nil)
	require.ErrorIs(t, err, ErrForbidden)

	for _, tt := range []struct {
		name    string
		library int
		op      DocumentOperation
		allowed bool
	}{
		{"editable view", 0, ViewDocument, true},
		{"editable write", 0, EditDocument, true},
		{"editable original", 0, GetOriginalDocument, false},
		{"editable manage", 0, ManageDocuments, false},
		{"read only view", 1, ViewDocument, true},
		{"read only write", 1, EditDocument, false},
		{"hidden view", 2, ViewDocument, false},
		{"unknown operation", 0, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			role, restricted, err := DocumentPermission(readerCtx, reader, libraries[tt.library].ID, 1, tt.op)
			require.NoError(t, err)
			require.True(t, restricted)
			require.Equal(t, tt.allowed, role.IsValid())
		})
	}
	write, err := ResolveKB(readerCtx, KBRequest{Caller: reader}, libraries[0], types.OrgRoleEditor, nil, nil)
	require.NoError(t, err)
	require.True(t, write.DocumentRestricted)
	require.Equal(t, types.TenantRoleViewer, write.Caller.Role)
	require.NoError(t, RequireKBWrite(write.Context(readerCtx), libraries[0]))
	_, err = ResolveKB(WithDocumentOperation(readerCtx, ManageDocuments), KBRequest{Caller: reader}, libraries[0], types.OrgRoleViewer, nil, nil)
	require.ErrorIs(t, err, ErrForbidden)

	t.Run("original grant requires the file operation and the exact library", func(t *testing.T) {
		update := DocumentLibraryUpdate{
			State:  DocumentPolicyRestricted,
			Grants: []DocumentGrant{{GroupID: group.ID, Role: DocumentGrantEditorDownload}},
		}
		require.NoError(t, store.SaveLibrary(adminCtx, libraries[0].ID, update))
		read, err := ResolveKB(readerCtx, KBRequest{Caller: reader}, libraries[0], types.OrgRoleViewer, nil, nil)
		require.NoError(t, err)
		require.False(t, read.AllowsRestrictedOriginal())
		originalCtx := WithDocumentOperation(readerCtx, GetOriginalDocument)
		original, err := ResolveKB(originalCtx, KBRequest{Caller: reader}, libraries[0], types.OrgRoleEditor, nil, nil)
		require.NoError(t, err)
		require.True(t, original.AllowsRestrictedOriginal())
		require.Equal(t, types.OrgRoleEditor, original.Permission)
		_, err = ResolveKB(originalCtx, KBRequest{Caller: reader}, libraries[1], types.OrgRoleEditor, nil, nil)
		require.ErrorIs(t, err, ErrForbidden)
		allowed, err := authorizeDocumentFile(readerCtx, file.FilePath, file.FilePath, GetOriginalDocument)
		require.NoError(t, err)
		require.True(t, allowed)
		allowed, err = authorizeDocumentFile(readerCtx, "local://1/files/unbound.md", "", GetOriginalDocument)
		require.NoError(t, err)
		require.False(t, allowed)
		update.Grants[0].Role = DocumentGrantEditor
		require.NoError(t, store.SaveLibrary(adminCtx, libraries[0].ID, update))
		_, err = authorizeDocumentFile(readerCtx, file.FilePath, file.FilePath, GetOriginalDocument)
		require.ErrorIs(t, err, ErrForbidden)
	})

	// Test a real removal and a new identity for the membership in the same workspace.
	require.NoError(t, db.Delete(&member).Error)
	require.False(t, DocumentVisible(readerCtx, libraries[0].ID, 1))
	require.NoError(t, db.Create(&types.TenantMember{UserID: reader.UserID, TenantID: 1, Role: reader.Role}).Error)
	require.False(t, DocumentVisible(readerCtx, libraries[0].ID, 1))
	group.Users = []string{reader.UserID}
	_, err = store.SaveGroup(adminCtx, group.ID, group)
	require.NoError(t, err)
	require.True(t, DocumentVisible(readerCtx, libraries[0].ID, 1))
}

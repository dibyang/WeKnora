package lite_smoke_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type documentAccessResponse[T any] struct {
	Data T `json:"data"`
}

type accessTestID struct {
	ID string `json:"id"`
}

type accessTestLogin struct {
	Token        string `json:"token"`
	ActiveTenant struct {
		ID uint64 `json:"id"`
	} `json:"active_tenant"`
}

type accessLabLinkState struct {
	State            string    `json:"state"`
	CutoverStartedAt time.Time `json:"cutover_started_at"`
	LinkCheck        struct {
		Status  string    `json:"status"`
		RetryAt time.Time `json:"retry_at"`
	} `json:"link_check"`
}

func documentAccessCall[T any](t *testing.T, client *http.Client, base, method, path, token string, payload any, status int) T {
	t.Helper()
	var response documentAccessResponse[T]
	doJSON(t, client, method, base+"/api/v1"+path, token, payload, status, &response)
	return response.Data
}

func TestDocumentAccessAcceptance(t *testing.T) {
	binary := os.Getenv("WEKNORA_DOCUMENT_ACCESS_TEST_BINARY")
	if binary == "" {
		t.Skip("Set WEKNORA_DOCUMENT_ACCESS_TEST_BINARY to the scratch Lite build")
	}
	root := findRepoRoot(t)
	dir := t.TempDir()
	evidencePath := filepath.Join(dir, "document-link-evidence.json")
	for _, name := range []string{"config", "migrations"} {
		require.NoError(t, os.CopyFS(filepath.Join(dir, name), os.DirFS(filepath.Join(root, name))))
	}
	var wecom *accessLabWeCom
	if os.Getenv("WEKNORA_ACCESS_LAB_WE_COM") == "1" {
		wecom = startAccessLabWeCom(t, dir)
	}
	var modelReplies []func(string) string
	if wecom != nil {
		modelReplies = append(modelReplies, wecom.citeRetrievedText)
	}
	s3 := accessLabS3(t)
	immediate := os.Getenv("WEKNORA_DOCUMENT_LOCAL_APP_LINKS_ONLY") == "true"
	cutover := &accessLabCutoverReply{waiting: make(chan struct{}, 1), resume: make(chan string, 1)}
	modelReplies = append(modelReplies, cutover.reply)
	llm := startLoopbackOpenAIServer(t, modelReplies...)
	port := strconv.Itoa(allocateFreePort(t))
	base := "http://127.0.0.1:" + port
	cmd := exec.Command(binary)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"ENV_FILE=", "REDIS_ADDR=", "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost",
		"SERVER_HOST=127.0.0.1", "SERVER_PORT="+port, "DB_DRIVER=sqlite", "RETRIEVE_DRIVER=sqlite",
		"DB_PATH="+filepath.Join(dir, "data", "test.db"), "STORAGE_TYPE=local", "APP_EXTERNAL_URL="+base,
		"LOCAL_STORAGE_BASE_DIR="+filepath.Join(dir, "data", "files"), "STREAM_MANAGER_TYPE=memory",
		"JWT_SECRET=isolated-document-access-test-secret-only", "SYSTEM_AES_KEY=0123456789abcdef0123456789abcdef",
		"NEO4J_ENABLE=false", "ENABLE_GRAPH_RAG=false", "WEKNORA_SANDBOX_MODE=disabled",
		"DUCKDB_SKIP_EXTENSION_LOAD=1",
		"DISABLE_REGISTRATION=false", "SSRF_WHITELIST=127.0.0.1,localhost", "CONCURRENCY_POOL_SIZE=2",
		"WEKNORA_DOCUMENT_LINK_EVIDENCE_FILE="+evidencePath,
	)
	if pgPort := os.Getenv("WEKNORA_ACCESS_LAB_PG_PORT"); pgPort != "" {
		validateLabPort(t, pgPort)
		qdrantPort := os.Getenv("WEKNORA_ACCESS_LAB_QDRANT_PORT")
		cmd.Env = append(cmd.Env, "DB_DRIVER=postgres", "DB_HOST=127.0.0.1", "DB_PORT="+pgPort,
			"DB_USER=weknora_lab", "DB_NAME=weknora_access_lab", "DB_PASSWORD=isolated-db-acceptance-only", "AUTO_RECOVER_DIRTY=false")
		if qdrantPort == "" {
			cmd.Env = append(cmd.Env, "RETRIEVE_DRIVER=postgres")
		} else {
			validateLabPort(t, qdrantPort)
			cmd.Env = append(cmd.Env, "RETRIEVE_DRIVER=qdrant", "QDRANT_HOST=127.0.0.1", "QDRANT_PORT="+qdrantPort, "QDRANT_USE_TLS=false")
		}
	}
	if s3 != "" {
		cmd.Env = append(cmd.Env, "STORAGE_TYPE=minio", "MINIO_USE_SSL=false", "MINIO_ENDPOINT="+s3,
			"MINIO_BUCKET_NAME="+accessLabBucket, "MINIO_ACCESS_KEY_ID="+accessLabAccessKey, "MINIO_SECRET_ACCESS_KEY="+accessLabSecretKey)
	}
	if wecom != nil {
		cmd.Env = append(cmd.Env, "GODEBUG=x509usefallbackroots=1", "WEKNORA_LOCAL_WECom_FIXTURE_CA="+wecom.caPath, "WEKNORA_WECOM_DOCUMENT_ORIGIN="+base)
	}
	var logs syncBuffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	require.NoError(t, cmd.Start())
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		select {
		case <-done:
		default:
			_ = cmd.Process.Kill()
			<-done
		}
		if t.Failed() {
			t.Logf("isolated server logs:\n%s", logs.String())
		}
	})
	client := &http.Client{Timeout: 25 * time.Second, Transport: &http.Transport{Proxy: nil}}
	waitForHealth(t, client, base, done, func() error { return waitErr }, &logs)

	const password = "AccessLab-Only-Password!26"
	login := func(t *testing.T, user string) accessTestLogin {
		t.Helper()
		var result accessTestLogin
		doJSON(t, client, http.MethodPost, base+"/api/v1/auth/login", "", map[string]any{
			"email": user + "@example.com", "password": password,
		}, http.StatusOK, &result)
		require.NotEmpty(t, result.Token)
		return result
	}
	for _, user := range []string{"access-admin", "access-viewer", "access-contributor"} {
		doJSON(t, client, http.MethodPost, base+"/api/v1/auth/register", "", map[string]any{
			"username": user, "email": user + "@example.com", "password": password,
		}, http.StatusCreated, nil)
	}
	admin := login(t, "access-admin")
	tenantRoute := "/tenants/" + strconv.FormatUint(admin.ActiveTenant.ID, 10)
	addMember := func(t *testing.T, user, role string) string {
		t.Helper()
		member := documentAccessCall[struct {
			UserID string `json:"user_id"`
		}](t, client, base, http.MethodPost,
			tenantRoute+"/members", admin.Token, map[string]string{"email": user + "@example.com", "role": role}, http.StatusCreated)
		require.NotEmpty(t, member.UserID)
		return member.UserID
	}
	switchWorkspace := func(t *testing.T, token string) string {
		t.Helper()
		var response accessTestLogin
		doJSON(t, client, http.MethodPost, base+"/api/v1/auth/switch-tenant", token,
			map[string]uint64{"tenant_id": admin.ActiveTenant.ID}, http.StatusOK, &response)
		require.NotEmpty(t, response.Token)
		return response.Token
	}
	viewerID := addMember(t, "access-viewer", "viewer")
	contributorID := addMember(t, "access-contributor", "contributor")
	viewer := switchWorkspace(t, login(t, "access-viewer").Token)
	contributor := switchWorkspace(t, login(t, "access-contributor").Token)

	embedding := createModel(t, client, base, admin.Token, map[string]any{
		"name": "smoke-embed-v1", "type": "Embedding", "source": "remote",
		"parameters": map[string]any{"provider": "openai", "base_url": llm.URL + "/v1", "api_key": "sk-synthetic", "interfaces": []string{"embeddings"}, "embedding_parameters": map[string]any{"dimension": embeddingDims}},
	})
	chat := createModel(t, client, base, admin.Token, map[string]any{
		"name": "smoke-chat-v1", "type": "KnowledgeQA", "source": "remote",
		"parameters": map[string]any{"provider": "openai", "base_url": llm.URL + "/v1", "api_key": "sk-synthetic", "interfaces": []string{"chat"}},
	})
	var labs, docs [3]string
	for i, name := range []string{"edit", "read", "hidden"} {
		labs[i] = documentAccessCall[accessTestID](t, client, base, http.MethodPost, "/knowledge-bases", admin.Token, map[string]any{
			"name": "Access lab " + name, "embedding_model_id": embedding, "summary_model_id": chat,
			"chunking_config": map[string]any{"chunk_size": 300, "chunk_overlap": 30, "separators": []string{"\n"}},
		}, http.StatusCreated).ID
		require.NotEmpty(t, labs[i])
		content := "# " + name + "\nHelios-7492 access-scope sample " + name
		if i == 0 {
			content += accessLabEmbeddedImage(t)
		}
		docs[i] = uploadMarkdownDocument(t, client, base, admin.Token, labs[i], name+".md", content)
		waitKnowledgeIndexed(t, client, base, admin.Token, docs[i], 45*time.Second)
	}

	groupRoute := "/document-access/groups"
	groupData := func(name string, users ...string) map[string]any {
		return map[string]any{"name": name, "user_ids": users}
	}
	editGroup := documentAccessCall[accessTestID](t, client, base, http.MethodPost, groupRoute, admin.Token,
		groupData("Project custom editors", viewerID, contributorID), http.StatusOK).ID
	readGroup := documentAccessCall[accessTestID](t, client, base, http.MethodPost, groupRoute, admin.Token,
		groupData("Project custom readers", viewerID, contributorID), http.StatusOK).ID
	require.NotEmpty(t, editGroup)
	require.NotEmpty(t, readGroup)
	linkEvidence := make(map[string]map[string]any)
	writeEvidence := func(t *testing.T, i int, evidence map[string]any) {
		t.Helper()
		linkEvidence[labs[i]] = evidence
		content, err := json.Marshal(linkEvidence)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(evidencePath+".next", content, 0644))
		require.NoError(t, os.Rename(evidencePath+".next", evidencePath))
	}
	settings := func(t *testing.T, i int, state string, groups []map[string]string) accessLabLinkState {
		t.Helper()
		return documentAccessCall[accessLabLinkState](t, client, base, http.MethodPut,
			"/knowledge-bases/"+labs[i]+"/document-access", admin.Token, map[string]any{"state": state, "grants": groups}, http.StatusOK)
	}
	checkLinks := func(t *testing.T, i int) accessLabLinkState {
		t.Helper()
		return documentAccessCall[accessLabLinkState](t, client, base, http.MethodPost,
			"/knowledge-bases/"+labs[i]+"/document-access/check", admin.Token, nil, http.StatusOK)
	}
	defaultGrants := [][]map[string]string{
		{{"group_id": editGroup, "role": "editor"}, {"group_id": readGroup, "role": "viewer"}},
		{{"group_id": editGroup, "role": "viewer"}},
		{},
	}

	runBrowser := func(t *testing.T, firstUse, verifiedUse, qaSession, scenario string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		defer cancel()
		script := filepath.Join(root, "tests", "lite_smoke", "testdata", "document-access-browser.cjs")
		browser := exec.CommandContext(ctx, "node", script, base, strconv.FormatUint(admin.ActiveTenant.ID, 10), labs[0], labs[1], labs[2], docs[0], docs[2], qaSession, password, firstUse, verifiedUse, evidencePath, scenario)
		output, err := browser.CombinedOutput()
		t.Logf("%s", output)
		require.NoError(t, err)
	}

	if immediate {
		t.Run("immediate", func(t *testing.T) {
			path := "/knowledge-bases/" + labs[0] + "/document-access"
			if s3 != "" {
				direct := storageDirectURL(t, s3, admin.ActiveTenant.ID, docs[0])
				require.Equal(t, http.StatusOK, accessLabURLStatus(t, client, direct))
				doJSON(t, client, http.MethodPut, base+"/api/v1"+path, admin.Token,
					map[string]any{"state": "preparing", "grants": defaultGrants[0]}, http.StatusConflict, nil)
				var current documentAccessResponse[struct {
					State  string           `json:"state"`
					Grants []map[string]any `json:"grants"`
				}]
				doJSON(t, client, http.MethodGet, base+"/api/v1"+path, admin.Token, nil, http.StatusOK, &current)
				require.Equal(t, "space", current.Data.State)
				require.Empty(t, current.Data.Grants)
				t.Log("An external link issuer leaves policy and grants unchanged")
				return
			}

			row := documentAccessCall[struct {
				FilePath string `json:"file_path"`
			}](t, client, base, http.MethodGet, "/knowledge/"+docs[0], admin.Token, nil, http.StatusOK)
			preview := "/api/v1/files/presigned-preview?file_path=" + url.QueryEscape(row.FilePath)
			var signed struct {
				URL string `json:"url"`
			}
			doJSON(t, client, http.MethodGet, base+preview, admin.Token, nil, http.StatusOK, &signed)
			require.Equal(t, http.StatusOK, accessLabURLStatus(t, client, signed.URL))
			legacyFiles := base + "/files?file_path=" + url.QueryEscape(row.FilePath)
			doJSON(t, client, http.MethodGet, legacyFiles, admin.Token, nil, http.StatusOK, nil)
			image := accessLabParsedImage(t, client, base, admin.Token, docs[0], row.FilePath)
			require.NotEmpty(t, image)
			liveReply := cutover.start(t, client, base, admin.Token, labs[0], chat)
			require.Equal(t, "restricted", settings(t, 0, "preparing", defaultGrants[0]).State)
			cutover.resume <- image
			cutover.check(t, <-liveReply, image)
			require.Equal(t, http.StatusNotFound, accessLabURLStatus(t, client, signed.URL))
			doJSON(t, client, http.MethodGet, legacyFiles, admin.Token, nil, http.StatusNotFound, nil)
			for _, original := range []string{"/download", "/preview"} {
				endpoint := base + "/api/v1/knowledge/" + docs[0] + original
				doJSON(t, client, http.MethodGet, endpoint, viewer, nil, http.StatusForbidden, nil)
				doJSON(t, client, http.MethodGet, endpoint, admin.Token, nil, http.StatusOK, nil)
			}
			attachment := base + "/api/v1/knowledge-bases/" + labs[0] + "/files?file_path=" + url.QueryEscape(image)
			doJSON(t, client, http.MethodGet, attachment, viewer, nil, http.StatusOK, nil)
			doJSON(t, client, http.MethodGet, attachment, "", nil, http.StatusUnauthorized, nil)
			require.Equal(t, "restricted", settings(t, 0, "restricted", nil).State)
			doJSON(t, client, http.MethodGet, attachment, viewer, nil, http.StatusNotFound, nil)
			require.Equal(t, "space", settings(t, 0, "space", nil).State)
			_, err := os.Stat(evidencePath)
			require.ErrorIs(t, err, os.ErrNotExist, "no per-library verification file")
			t.Log("Enable, update, revoke and restore are immediate; old originals and attachments obey the current policy")
		})
		if s3 == "" && os.Getenv("WEKNORA_DOCUMENT_ACCESS_BROWSER_TEST") == "1" {
			t.Run("immediate-browser", func(t *testing.T) {
				runBrowser(t, labs[1], "", "", "immediate")
			})
		}
		return
	}

	var parsedAttachment, legacyDocumentURL string
	t.Run("A-04", func(t *testing.T) {
		row := documentAccessCall[struct {
			FilePath string `json:"file_path"`
		}](t, client, base, http.MethodGet,
			"/knowledge/"+docs[0], admin.Token, nil, http.StatusOK)
		require.NotEmpty(t, row.FilePath)
		preview := "/files/presigned-preview?file_path=" + url.QueryEscape(row.FilePath)
		var signed struct {
			URL string `json:"url"`
		}
		doJSON(t, client, http.MethodGet, base+"/api/v1"+preview, admin.Token, nil, http.StatusOK, &signed)
		old := signed.URL
		legacyDocumentURL = old
		require.NotEmpty(t, old)
		response, err := client.Get(old)
		require.NoError(t, err)
		response.Body.Close()
		require.Equal(t, http.StatusOK, response.StatusCode)
		var media string
		var liveReply <-chan accessLabStreamResult
		media = accessLabParsedImage(t, client, base, admin.Token, docs[0], row.FilePath)
		liveReply = cutover.start(t, client, base, admin.Token, labs[0], chat)
		var directURL string
		if s3 != "" {
			directURL = storageDirectURL(t, s3, admin.ActiveTenant.ID, docs[0])
			require.Equal(t, http.StatusOK, accessLabURLStatus(t, client, directURL))
		}
		doJSON(t, client, http.MethodPut, base+"/api/v1/knowledge-bases/"+labs[0]+"/document-access", admin.Token,
			map[string]any{"state": "restricted", "grants": defaultGrants[0], "links_verified": true}, http.StatusBadRequest, nil)
		preparing := settings(t, 0, "preparing", defaultGrants[0])
		require.Equal(t, "preparing", preparing.State)
		require.Equal(t, "needs_ops", preparing.LinkCheck.Status)
		require.False(t, preparing.CutoverStartedAt.IsZero())
		doJSON(t, client, http.MethodPut, base+"/api/v1/knowledge-bases/"+labs[0]+"/document-access", admin.Token,
			map[string]any{"state": "restricted", "grants": defaultGrants[0], "links_verified": true}, http.StatusBadRequest, nil)
		t.Log("Without server evidence, preparation requires operations and rejects a client confirmation")
		if liveReply != nil {
			cutover.resume <- media
			cutover.check(t, <-liveReply, media)
		}
		doJSON(t, client, http.MethodGet, base+"/api/v1"+preview, admin.Token, nil, http.StatusNotFound, nil)
		response, err = client.Get(old)
		require.NoError(t, err)
		response.Body.Close()
		require.Equal(t, http.StatusNotFound, response.StatusCode)
		expiry := time.Now().UTC().Add(2 * time.Second)
		if directURL != "" {
			require.Equal(t, http.StatusOK, accessLabURLStatus(t, client, directURL), "the object store still honors an unexpired direct URL")
			// This fixture knows the only direct link was signed for five seconds.
			expiry = time.Now().UTC().Add(5 * time.Second)
		}
		writeEvidence(t, 0, map[string]any{"cutover_started_at": preparing.CutoverStartedAt, "all_links_invalid_at": expiry})
		waiting := checkLinks(t, 0)
		require.Equal(t, "preparing", waiting.State)
		require.Equal(t, "waiting", waiting.LinkCheck.Status)
		require.True(t, waiting.LinkCheck.RetryAt.Equal(expiry))
		t.Log("The server reports a known expiry and stays in preparation")
		if directURL != "" {
			require.Eventually(t, func() bool { return accessLabURLStatus(t, client, directURL) == http.StatusForbidden }, 15*time.Second, 250*time.Millisecond)
			t.Log("Storage direct URL expired and the object store returned 403 before restriction was enabled")
		}
		require.Eventually(t, func() bool { return !time.Now().UTC().Before(expiry) }, 8*time.Second, 100*time.Millisecond)
		require.Equal(t, "restricted", checkLinks(t, 0).State)
		t.Log("The server enables restrictions after the verified expiry without a client confirmation")
		for _, path := range []string{"/knowledge/" + docs[0] + "/preview", "/knowledge/" + docs[0] + "/download"} {
			doJSON(t, client, http.MethodGet, base+"/api/v1"+path, viewer, nil, http.StatusForbidden, nil)
			doJSON(t, client, http.MethodGet, base+"/api/v1"+path, admin.Token, nil, http.StatusOK, nil)
		}
		doJSON(t, client, http.MethodPost, base+"/api/v1/knowledge-bases/"+labs[0]+"/knowledge/batch-download", viewer,
			map[string][]string{"ids": {docs[0]}}, http.StatusForbidden, nil)
		attachment := base + "/api/v1/knowledge-bases/" + labs[0] + "/files?file_path=" + url.QueryEscape(row.FilePath)
		doJSON(t, client, http.MethodGet, attachment, viewer, nil, http.StatusForbidden, nil)
		doJSON(t, client, http.MethodGet, attachment, admin.Token, nil, http.StatusForbidden, nil)
		if media != "" {
			parsedAttachment = base + "/api/v1/knowledge-bases/" + labs[0] + "/files?file_path=" + url.QueryEscape(media)
			doJSON(t, client, http.MethodGet, parsedAttachment, "", nil, http.StatusUnauthorized, nil)
			doJSON(t, client, http.MethodGet, parsedAttachment, viewer, nil, http.StatusOK, nil)
			t.Log("The parsed attachment is accessible only through the authenticated document scope")
		}
	})

	for i := range labs {
		current := documentAccessCall[struct {
			State string `json:"state"`
		}](t, client, base, http.MethodGet,
			"/knowledge-bases/"+labs[i]+"/document-access", admin.Token, nil, http.StatusOK)
		if current.State == "restricted" {
			continue
		}
		// No direct links were created for these fixture libraries.
		writeEvidence(t, i, map[string]any{"proxy_only": true})
		require.Equal(t, "restricted", settings(t, i, "preparing", defaultGrants[i]).State)
	}

	t.Run("A-01", func(t *testing.T) {
		list := documentAccessCall[[]accessTestID](t, client, base, http.MethodGet, "/knowledge-bases", viewer, nil, http.StatusOK)
		var visible []string
		for _, kb := range list {
			visible = append(visible, kb.ID)
		}
		require.Contains(t, visible, labs[0])
		require.Contains(t, visible, labs[1])
		require.NotContains(t, visible, labs[2])
		for i, library := range labs {
			status := http.StatusOK
			if i == 2 {
				status = http.StatusNotFound
			}
			rows := documentAccessCall[[]accessTestID](t, client, base, http.MethodGet,
				"/knowledge-bases/"+library+"/knowledge", viewer, nil, status)
			if status == http.StatusOK {
				require.Contains(t, rows, accessTestID{ID: docs[i]})
			}
			doJSON(t, client, http.MethodGet, base+"/api/v1/chunks/"+docs[i], viewer, nil, status, nil)
		}
		batch := url.Values{}
		for _, id := range docs {
			batch.Add("ids", id)
		}
		items := documentAccessCall[[]accessTestID](t, client, base, http.MethodGet, "/knowledge/batch?"+batch.Encode(), viewer, nil, http.StatusOK)
		visible = nil
		for _, item := range items {
			visible = append(visible, item.ID)
		}
		require.ElementsMatch(t, docs[:2], visible)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[2], viewer, nil, http.StatusNotFound, nil)
	})
	t.Run("A-02", func(t *testing.T) {
		for i := 0; i < 2; i++ {
			doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[i], contributor, nil, http.StatusOK, nil)
			doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[i]+"/download", contributor, nil, http.StatusForbidden, nil)
			doJSON(t, client, http.MethodPost, base+"/api/v1/knowledge-bases/copy", contributor,
				map[string]string{"source_id": labs[i]}, http.StatusForbidden, nil)
		}
		doJSON(t, client, http.MethodDelete, base+"/api/v1/knowledge/"+docs[0], contributor, nil, http.StatusForbidden, nil)
		task := documentAccessCall[struct {
			TaskID string `json:"task_id"`
		}](t, client, base, http.MethodPost,
			"/knowledge-bases/copy", admin.Token, map[string]string{"source_id": labs[0]}, http.StatusOK)
		require.NotEmpty(t, task.TaskID)
		waitTaskProgressCompleted(t, client, base+"/api/v1/knowledge-bases/copy/progress/"+task.TaskID, admin.Token, 30*time.Second)
	})
	t.Run("A-03", func(t *testing.T) {
		doJSON(t, client, http.MethodPut, base+"/api/v1"+groupRoute+"/"+editGroup, admin.Token,
			groupData("Project custom editors", contributorID), http.StatusOK, nil)
		t.Cleanup(func() {
			doJSON(t, client, http.MethodPut, base+"/api/v1"+groupRoute+"/"+editGroup, admin.Token,
				groupData("Project custom editors", viewerID, contributorID), http.StatusOK, nil)
			doJSON(t, client, http.MethodPut, base+"/api/v1"+groupRoute+"/"+readGroup, admin.Token,
				groupData("Project custom readers", viewerID, contributorID), http.StatusOK, nil)
		})
		library := documentAccessCall[struct {
			Permission string `json:"my_permission"`
		}](t, client, base, http.MethodGet,
			"/knowledge-bases/"+labs[0], viewer, nil, http.StatusOK)
		require.Equal(t, "viewer", library.Permission)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[1], viewer, nil, http.StatusNotFound, nil)
		doJSON(t, client, http.MethodPut, base+"/api/v1"+groupRoute+"/"+readGroup, admin.Token,
			groupData("Project custom readers", contributorID), http.StatusOK, nil)
		for _, path := range []string{"/knowledge/" + docs[0], "/chunks/" + docs[0]} {
			doJSON(t, client, http.MethodGet, base+"/api/v1"+path, viewer, nil, http.StatusNotFound, nil)
		}
		doJSON(t, client, http.MethodPut, base+"/api/v1/knowledge/"+docs[0], viewer,
			map[string]string{"title": "Denied edit"}, http.StatusForbidden, nil)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[0]+"/download", viewer, nil, http.StatusForbidden, nil)
		if parsedAttachment != "" {
			doJSON(t, client, http.MethodGet, parsedAttachment, viewer, nil, http.StatusNotFound, nil)
			t.Log("The previously allowed attachment URL fails on the first request after revocation")
		}
		visible := documentAccessCall[[]accessTestID](t, client, base, http.MethodGet, "/knowledge-bases", viewer, nil, http.StatusOK)
		require.NotContains(t, visible, accessTestID{ID: labs[0]})
		hits := documentAccessCall[[]accessTestID](t, client, base, http.MethodPost,
			"/knowledge-search", viewer, map[string]any{"query": "Helios-7492", "knowledge_base_ids": labs}, http.StatusOK)
		require.Empty(t, hits)
	})
	var qaSessionID string
	t.Run("A-05", func(t *testing.T) {
		sess := documentAccessCall[accessTestID](t, client, base, http.MethodPost, "/sessions", contributor, map[string]string{"title": "Document access Q&A"}, http.StatusCreated)
		qaSessionID = sess.ID
		answer := streamKnowledgeQA(t, client, base, contributor, sess.ID, map[string]any{
			"query": "What is the Helios-7492 codename?", "knowledge_base_ids": []string{labs[2]}, "summary_model_id": chat, "disable_title": true,
		})
		require.Contains(t, answer, "Helios-7492")
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[2], admin.Token, nil, http.StatusOK, nil)
		defaultLibrary := documentAccessCall[accessTestID](t, client, base, http.MethodPost,
			"/knowledge-bases", admin.Token, map[string]string{"name": "Ordinary space", "embedding_model_id": embedding}, http.StatusCreated)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge-bases/"+defaultLibrary.ID, viewer, nil, http.StatusOK, nil)
		key := documentAccessCall[struct {
			Token string `json:"token"`
		}](t, client, base, http.MethodPost,
			tenantRoute+"/api-keys", admin.Token, map[string]any{
				"name": "Local acceptance", "knowledge_base_ids": []string{labs[0]}, "capabilities": []string{"retrieve"},
			}, http.StatusCreated)
		require.NotEmpty(t, key.Token)
		for i, status := range []int{http.StatusOK, http.StatusForbidden} {
			req, err := http.NewRequest(http.MethodGet, base+"/api/v1/knowledge/"+docs[i], nil)
			require.NoError(t, err)
			req.Header.Set("X-API-Key", key.Token)
			resp, err := client.Do(req)
			require.NoError(t, err)
			resp.Body.Close()
			require.Equal(t, status, resp.StatusCode)
		}
		if wecom != nil {
			wecom.checkAnswer(t, client, base, admin.Token, labs[2], docs[2], chat)
		}
	})
	t.Run("A-06", func(t *testing.T) {
		for i, role := range []string{"editor", "viewer"} {
			library := documentAccessCall[struct {
				Permission string `json:"my_permission"`
			}](t, client, base, http.MethodGet,
				"/knowledge-bases/"+labs[i], viewer, nil, http.StatusOK)
			require.Equal(t, role, library.Permission)
		}
		doJSON(t, client, http.MethodPut, base+"/api/v1/knowledge-bases/"+labs[0]+"/document-access", admin.Token, map[string]any{
			"state": "restricted", "grants": []map[string]string{{"group_id": editGroup, "role": "admin"}},
		}, http.StatusBadRequest, nil)
	})
	t.Run("A-07", func(t *testing.T) {
		doc := uploadMarkdownDocument(t, client, base, viewer, labs[0], "viewer-edit.md", "# Allowed viewer upload\nHelios-7492")
		waitKnowledgeIndexed(t, client, base, viewer, doc, 45*time.Second)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+doc, viewer, nil, http.StatusOK, nil)
		draft := documentAccessCall[accessTestID](t, client, base, http.MethodPost,
			"/knowledge-bases/"+labs[0]+"/knowledge/manual", viewer, map[string]string{
				"title": "Viewer creates a document", "content": "first version", "status": "draft",
			}, http.StatusOK)
		require.NotEmpty(t, draft.ID)
		doJSON(t, client, http.MethodPut, base+"/api/v1/knowledge/manual/"+draft.ID, viewer, map[string]string{
			"title": "Viewer edits a document", "content": "second version", "status": "draft",
		}, http.StatusOK, nil)
		doJSON(t, client, http.MethodDelete, base+"/api/v1/knowledge/"+doc, viewer, nil, http.StatusForbidden, nil)
		doJSON(t, client, http.MethodPut, base+"/api/v1/knowledge/manual/"+docs[1], viewer, map[string]string{
			"title": "Denied read-only edit", "content": "should never be persisted", "status": "draft",
		}, http.StatusForbidden, nil)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+doc+"/download", viewer, nil, http.StatusForbidden, nil)
		doJSON(t, client, http.MethodPut, base+"/api/v1/knowledge-bases/"+labs[0]+"/document-access", viewer,
			map[string]string{"state": "space"}, http.StatusForbidden, nil)
		doJSON(t, client, http.MethodPost, base+"/api/v1/knowledge-bases", viewer, map[string]string{"name": "Denied space create"}, http.StatusForbidden, nil)
	})
	t.Run("A-08", func(t *testing.T) {
		tag := documentAccessCall[accessTestID](t, client, base, http.MethodPost, "/knowledge-bases/"+labs[2]+"/tags",
			admin.Token, map[string]string{"name": "Restricted test tag"}, http.StatusOK)
		doJSON(t, client, http.MethodPut, base+"/api/v1/knowledge/tags", admin.Token, map[string]any{
			"kb_id": labs[2], "knowledge_ids": []string{docs[2]}, "tag_ids": []string{tag.ID},
		}, http.StatusOK, nil)
		for _, keywordOnly := range []bool{true, false} {
			type searchHit struct {
				KnowledgeBaseID string `json:"knowledge_base_id"`
				Content         string `json:"content"`
				KnowledgeTitle  string `json:"knowledge_title"`
			}
			query := map[string]any{
				"query": "Helios-7492", "knowledge_base_ids": labs, "disable_vector_match": keywordOnly, "rerank": map[string]bool{"enabled": false},
			}
			hits := documentAccessCall[[]searchHit](t, client, base, http.MethodPost, "/knowledge-search", viewer, query, http.StatusOK)
			require.NotEmpty(t, hits)
			for _, hit := range hits {
				require.Contains(t, labs[:2], hit.KnowledgeBaseID)
				require.NotContains(t, hit.Content, "sample hidden")
				require.NotContains(t, hit.KnowledgeTitle, "hidden")
			}
			query["match_count"] = 1
			limited := documentAccessCall[[]searchHit](t, client, base, http.MethodPost, "/knowledge-search", viewer, query, http.StatusOK)
			require.Len(t, limited, 1)
			require.Contains(t, labs[:2], limited[0].KnowledgeBaseID)
			for _, target := range []map[string]any{
				{"knowledge_base_ids": []string{labs[2]}},
				{"knowledge_ids": []string{docs[2]}},
				{"mentioned_items": []map[string]string{{"id": tag.ID, "kb_id": labs[2], "type": "tag"}}},
			} {
				target["query"] = "Helios-7492"
				target["disable_vector_match"] = keywordOnly
				target["rerank"] = map[string]bool{"enabled": false}
				result := documentAccessCall[[]accessTestID](t, client, base, http.MethodPost, "/knowledge-search", viewer, target, http.StatusOK)
				require.Empty(t, result)
			}
		}
	})
	t.Run("A-09", func(t *testing.T) {
		doJSON(t, client, http.MethodDelete, base+"/api/v1"+tenantRoute+"/members/"+viewerID, admin.Token, nil, http.StatusOK, nil)
		cross := addMember(t, "access-viewer", "viewer")
		require.Equal(t, viewerID, cross)
		viewer = switchWorkspace(t, login(t, "access-viewer").Token)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[0], viewer, nil, http.StatusNotFound, nil)
		doJSON(t, client, http.MethodPut, base+"/api/v1"+groupRoute+"/"+editGroup, admin.Token,
			groupData("Project custom editors", viewerID, contributorID), http.StatusOK, nil)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[0], viewer, nil, http.StatusOK, nil)
	})
	t.Run("A-10", func(t *testing.T) {
		downloadGroup := documentAccessCall[accessTestID](t, client, base, http.MethodPost, groupRoute, admin.Token,
			groupData("Original file editors", viewerID), http.StatusOK).ID
		t.Cleanup(func() {
			settings(t, 0, "restricted", defaultGrants[0])
			doJSON(t, client, http.MethodDelete, base+"/api/v1"+groupRoute+"/"+downloadGroup, admin.Token, nil, http.StatusOK, nil)
		})
		withDownload := append(append([]map[string]string{}, defaultGrants[0]...),
			map[string]string{"group_id": downloadGroup, "role": "editor_download"})
		settings(t, 0, "restricted", withDownload)
		getPrivilege := func(token string, library int) bool {
			row := documentAccessCall[struct {
				Download bool `json:"my_can_download_original"`
			}](t, client, base, http.MethodGet, "/knowledge-bases/"+labs[library], token, nil, http.StatusOK)
			return row.Download
		}
		require.True(t, getPrivilege(viewer, 0))
		require.False(t, getPrivilege(viewer, 1))
		require.False(t, getPrivilege(contributor, 0))
		requestOriginal := func(method, path string, payload []byte) []byte {
			req, err := http.NewRequestWithContext(t.Context(), method, base+"/api/v1"+path, bytes.NewReader(payload))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+viewer)
			if payload != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			resp, err := client.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode, path)
			content, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			return content
		}
		download := "/knowledge/" + docs[0] + "/download"
		preview := "/knowledge/" + docs[0] + "/preview"
		batch := "/knowledge-bases/" + labs[0] + "/knowledge/batch-download"
		original := requestOriginal(http.MethodGet, download, nil)
		require.Contains(t, string(original), "Helios-7492 access-scope sample edit")
		require.Equal(t, original, requestOriginal(http.MethodGet, preview, nil))
		items, err := json.Marshal(map[string][]string{"ids": {docs[0]}})
		require.NoError(t, err)
		zipBytes := requestOriginal(http.MethodPost, batch, items)
		archive, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
		require.NoError(t, err)
		require.Len(t, archive.File, 1)
		entry, err := archive.File[0].Open()
		require.NoError(t, err)
		member, err := io.ReadAll(entry)
		require.NoError(t, entry.Close())
		require.NoError(t, err)
		require.Equal(t, original, member)
		doJSON(t, client, http.MethodPost, base+"/api/v1"+batch, viewer,
			map[string][]string{"ids": {docs[0], docs[1]}}, http.StatusNotFound, nil)
		doJSON(t, client, http.MethodGet, base+"/api/v1"+download, contributor, nil, http.StatusForbidden, nil)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[1]+"/download", viewer, nil, http.StatusForbidden, nil)
		require.Equal(t, http.StatusNotFound, accessLabURLStatus(t, client, legacyDocumentURL))
		doJSON(t, client, http.MethodDelete, base+"/api/v1/knowledge/"+docs[0], viewer, nil, http.StatusForbidden, nil)
		doJSON(t, client, http.MethodPost, base+"/api/v1/knowledge-bases/copy", viewer,
			map[string]string{"source_id": labs[0]}, http.StatusForbidden, nil)
		doJSON(t, client, http.MethodPut, base+"/api/v1"+groupRoute+"/"+downloadGroup, admin.Token,
			groupData("Original file editors"), http.StatusOK, nil)
		require.False(t, getPrivilege(viewer, 0))
		for _, path := range []string{download, preview} {
			doJSON(t, client, http.MethodGet, base+"/api/v1"+path, viewer, nil, http.StatusForbidden, nil)
		}
		doJSON(t, client, http.MethodPost, base+"/api/v1"+batch, viewer,
			map[string][]string{"ids": {docs[0]}}, http.StatusForbidden, nil)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[0], viewer, nil, http.StatusOK, nil)
	})
	if os.Getenv("WEKNORA_DOCUMENT_ACCESS_BROWSER_TEST") == "1" {
		t.Run("browser", func(t *testing.T) {
			var browserLibraries [2]string
			for i, name := range []string{"Document access first use", "Document access verified use"} {
				browserLibraries[i] = documentAccessCall[accessTestID](t, client, base, http.MethodPost,
					"/knowledge-bases", admin.Token, map[string]string{"name": name, "embedding_model_id": embedding}, http.StatusCreated).ID
			}
			linkEvidence[browserLibraries[1]] = map[string]any{"proxy_only": true}
			content, err := json.Marshal(linkEvidence)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(evidencePath, content, 0644))
			runBrowser(t, browserLibraries[0], browserLibraries[1], qaSessionID, "")
		})
	}
	t.Run("rollback", func(t *testing.T) {
		library := "/knowledge-bases/" + labs[2] + "/document-access"
		settings(t, 2, "space", defaultGrants[2])
		config := documentAccessCall[struct{ State string }](t, client, base, http.MethodGet, library, admin.Token, nil, http.StatusOK)
		require.Equal(t, "space", config.State)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[2], viewer, nil, http.StatusOK, nil)
		groups := documentAccessCall[[]accessTestID](t, client, base, http.MethodGet, groupRoute, admin.Token, nil, http.StatusOK)
		require.ElementsMatch(t, []accessTestID{{ID: editGroup}, {ID: readGroup}}, groups)
		require.Equal(t, "restricted", settings(t, 2, "preparing", defaultGrants[2]).State)
		doJSON(t, client, http.MethodGet, base+"/api/v1/knowledge/"+docs[2], viewer, nil, http.StatusNotFound, nil)
	})

	t.Run("audit", func(t *testing.T) {
		const actionQuery = "?action=document_access.changed"
		group := documentAccessCall[accessTestID](t, client, base, http.MethodPost, groupRoute, admin.Token,
			groupData("Temporary audit group", viewerID), http.StatusOK)
		doJSON(t, client, http.MethodDelete, base+"/api/v1"+groupRoute+"/"+group.ID, admin.Token, nil, http.StatusOK, nil)
		type auditEntries []struct {
			Actor   string    `json:"actor_user_id"`
			Time    time.Time `json:"created_at"`
			Target  string    `json:"target_id"`
			Details struct {
				Before struct {
					State string   `json:"state"`
					Users []string `json:"user_ids"`
				} `json:"before"`
				After *struct{ State string } `json:"after"`
			} `json:"details"`
		}
		groupRows := documentAccessCall[auditEntries](t, client, base, http.MethodGet,
			tenantRoute+"/audit-log"+actionQuery, admin.Token, nil, http.StatusOK)
		require.NotEmpty(t, groupRows)
		require.Equal(t, group.ID, groupRows[0].Target)
		require.Equal(t, []string{viewerID}, groupRows[0].Details.Before.Users)
		require.Nil(t, groupRows[0].Details.After)
		require.NotEmpty(t, groupRows[0].Actor)
		require.False(t, groupRows[0].Time.IsZero())

		kbRows := documentAccessCall[auditEntries](t, client, base, http.MethodGet,
			"/knowledge-bases/"+labs[2]+"/activity"+actionQuery, admin.Token, nil, http.StatusOK)
		require.NotEmpty(t, kbRows)
		require.Equal(t, labs[2], kbRows[0].Target)
		require.Equal(t, "preparing", kbRows[0].Details.Before.State)
		require.NotNil(t, kbRows[0].Details.After)
		require.Equal(t, "restricted", kbRows[0].Details.After.State)
	})
}

package lite_smoke_test

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/stretchr/testify/require"
)

const (
	accessLabBucket    = "weknora-access-lab"
	accessLabAccessKey = "weknora-lab-s3"
	accessLabSecretKey = "only-for-isolated-access-acceptance"
	accessLabBotID     = "weknora-loopback-bot"
	accessLabBotSecret = "weknora-loopback-bot-secret"
)

func validateLabPort(t *testing.T, raw string) {
	t.Helper()
	port, err := strconv.Atoi(raw)
	require.NoError(t, err)
	require.True(t, port >= 1024 && port <= 65535)
}

func accessLabS3(t *testing.T) string {
	t.Helper()
	endpoint := os.Getenv("WEKNORA_ACCESS_LAB_S3")
	if endpoint != "" {
		host, port, err := net.SplitHostPort(endpoint)
		require.NoError(t, err)
		require.Equal(t, "127.0.0.1", host)
		validateLabPort(t, port)
	}
	return endpoint
}

func storageDirectURL(t *testing.T, endpoint string, tenantID uint64, documentID string) string {
	t.Helper()
	store, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(accessLabAccessKey, accessLabSecretKey, ""),
		Region: "us-east-1",
	})
	require.NoError(t, err)
	var key string
	for object := range store.ListObjects(t.Context(), accessLabBucket, minio.ListObjectsOptions{
		Prefix: fmt.Sprintf("%d/%s/", tenantID, documentID), Recursive: true,
	}) {
		require.NoError(t, object.Err)
		require.Empty(t, key, "the test document should have a single original object")
		key = object.Key
	}
	require.NotEmpty(t, key)
	link, err := store.PresignedGetObject(t.Context(), accessLabBucket, key, 5*time.Second, nil)
	require.NoError(t, err)
	require.Equal(t, endpoint, link.Host)
	return link.String()
}

func accessLabURLStatus(t *testing.T, client *http.Client, address string) int {
	t.Helper()
	resp, err := client.Get(address)
	if err != nil {
		t.Error(err)
		return 0
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func accessLabEmbeddedImage(t *testing.T) string {
	t.Helper()
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 96, 96))))
	return "\n\n![Acceptance attachment](data:image/png;base64," + base64.StdEncoding.EncodeToString(data.Bytes()) + ")"
}

var accessLabStoredFile = regexp.MustCompile(`resource://[A-Za-z0-9_-]{22}`)

func accessLabParsedImage(t *testing.T, client *http.Client, base, token, docID, original string) string {
	t.Helper()
	chunks := documentAccessCall[[]struct {
		Content   string `json:"content"`
		ImageInfo string `json:"image_info"`
	}](t, client, base, http.MethodGet, "/chunks/"+docID, token, nil, http.StatusOK)
	for _, chunk := range chunks {
		for _, path := range accessLabStoredFile.FindAllString(chunk.Content+"\n"+chunk.ImageInfo, -1) {
			if path != original {
				return path
			}
		}
	}
	t.Fatal("the parsed chunks did not reference the embedded image")
	return ""
}

const accessLabCutoverQuestion = "A04CutoverInFlight Helios-7492"

type accessLabCutoverReply struct {
	waiting chan struct{}
	resume  chan string
}

type accessLabStreamResult struct {
	answer string
	err    error
}

func (lab *accessLabCutoverReply) reply(prompt string) string {
	if !strings.Contains(prompt, accessLabCutoverQuestion) {
		return ""
	}
	select {
	case lab.waiting <- struct{}{}:
	default:
		return ""
	}
	select {
	case media := <-lab.resume:
		return "\n\n![Cutover attachment](" + media + ")"
	case <-time.After(15 * time.Second):
		return ""
	}
}

func (lab *accessLabCutoverReply) start(t *testing.T, client *http.Client, base, token, kbID, modelID string) <-chan accessLabStreamResult {
	t.Helper()
	session := documentAccessCall[accessTestID](t, client, base, http.MethodPost, "/sessions", token,
		map[string]string{"title": "Document link cutover"}, http.StatusCreated)
	body, err := json.Marshal(map[string]any{
		"query": accessLabCutoverQuestion, "knowledge_base_ids": []string{kbID}, "summary_model_id": modelID, "disable_title": true,
	})
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		base+"/api/v1/knowledge-chat/"+session.ID+"?resource_urls=public", bytes.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")
	result := make(chan accessLabStreamResult, 1)
	go func() { result <- readAccessLabAnswer(client, request) }()
	select {
	case <-lab.waiting:
	case reply := <-result:
		t.Fatalf("stream ended before the permission change: %v", reply.err)
	case <-time.After(15 * time.Second):
		t.Fatal("mock model did not receive the question before the permission change")
	}
	return result
}

func readAccessLabAnswer(client *http.Client, request *http.Request) accessLabStreamResult {
	response, err := client.Do(request)
	if err != nil {
		return accessLabStreamResult{err: err}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return accessLabStreamResult{err: fmt.Errorf("stream HTTP %d: %s", response.StatusCode, body)}
	}
	var answer strings.Builder
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		value, ok := strings.CutPrefix(strings.TrimSpace(scanner.Text()), "data:")
		value = strings.TrimSpace(value)
		if !ok || value == "" || value == "[DONE]" {
			continue
		}
		var event struct {
			Type    string `json:"response_type"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(value), &event); err != nil {
			return accessLabStreamResult{err: err}
		}
		if event.Type == "error" {
			return accessLabStreamResult{err: fmt.Errorf("SSE error: %s", event.Content)}
		}
		if event.Type == "answer" {
			answer.WriteString(event.Content)
		}
	}
	return accessLabStreamResult{answer: answer.String(), err: scanner.Err()}
}

func (lab *accessLabCutoverReply) check(t *testing.T, result accessLabStreamResult, media string) {
	t.Helper()
	require.NoError(t, result.err)
	require.Contains(t, result.answer, "![Cutover attachment]("+media+")")
	require.NotContains(t, result.answer, "/r/")
	require.NotContains(t, result.answer, "X-Amz-Signature")
	t.Log("An answer already streaming at cutover returned no anonymous attachment link after preparation began")
}

type accessLabWeCom struct {
	url    string
	caPath string
	answer chan string
	errors chan error
}

type accessLabWeComFrame struct {
	Cmd     string            `json:"cmd"`
	Headers map[string]string `json:"headers"`
	Body    struct {
		BotID  string `json:"bot_id"`
		Secret string `json:"secret"`
		Stream struct {
			Finish  bool   `json:"finish"`
			Content string `json:"content"`
		} `json:"stream"`
	} `json:"body"`
}

func startAccessLabWeCom(t *testing.T, dir string) *accessLabWeCom {
	t.Helper()
	lab := &accessLabWeCom{answer: make(chan string, 1), errors: make(chan error, 1)}
	upgrader := websocket.Upgrader{}
	peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err == nil {
			defer conn.Close()
			err = lab.exchange(conn)
		}
		if err != nil {
			select {
			case lab.errors <- err:
			default:
			}
		}
	}))
	t.Cleanup(peer.Close)
	lab.url = "wss" + strings.TrimPrefix(peer.URL, "https")
	lab.caPath = filepath.Join(dir, "wecom-peer.pem")
	require.NoError(t, os.WriteFile(lab.caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: peer.Certificate().Raw}), 0o600))
	return lab
}

func (lab *accessLabWeCom) exchange(conn *websocket.Conn) error {
	_ = conn.SetReadDeadline(time.Now().Add(35 * time.Second))
	var subscribe accessLabWeComFrame
	if err := conn.ReadJSON(&subscribe); err != nil {
		return err
	}
	if subscribe.Cmd != "aibot_subscribe" || subscribe.Body.BotID != accessLabBotID || subscribe.Body.Secret != accessLabBotSecret {
		return fmt.Errorf("unexpected WeCom subscription frame")
	}
	if err := conn.WriteJSON(map[string]any{"headers": subscribe.Headers, "errcode": 0}); err != nil {
		return err
	}
	const requestID = "acceptance-message-01"
	if err := conn.WriteJSON(map[string]any{
		"cmd": "aibot_msg_callback", "headers": map[string]string{"req_id": requestID},
		"body": map[string]any{
			"msgid": requestID, "aibotid": accessLabBotID, "chatid": "access-lab-chat", "chattype": "single",
			"msgtype": "text", "from": map[string]string{"userid": "access-lab-member"},
			"text": map[string]string{"content": "Helios-7492 access-scope sample hidden"},
		},
	}); err != nil {
		return err
	}
	for {
		var frame accessLabWeComFrame
		if err := conn.ReadJSON(&frame); err != nil {
			return err
		}
		if frame.Cmd != "aibot_respond_msg" || frame.Headers["req_id"] != requestID || !frame.Body.Stream.Finish {
			continue
		}
		select {
		case lab.answer <- frame.Body.Stream.Content:
		default:
		}
		return nil
	}
}

func (lab *accessLabWeCom) citeRetrievedText(prompt string) string {
	context, _, found := strings.Cut(prompt, "<content># hidden\nHelios-7492 access-scope sample hidden")
	if !found {
		return ""
	}
	const tag = `<chunk id="`
	start := strings.LastIndex(context, tag)
	if start < 0 {
		return ""
	}
	alias, _, _ := strings.Cut(context[start+len(tag):], `"`)
	return fmt.Sprintf(` <ref id="%s"/>`, alias)
}

func (lab *accessLabWeCom) checkAnswer(t *testing.T, client *http.Client, base, admin, kbID, docID, modelID string) {
	t.Helper()
	agent := documentAccessCall[accessTestID](t, client, base, http.MethodPost, "/agents", admin, map[string]any{
		"name": "WeCom local protocol acceptance", "config": map[string]any{
			"agent_mode": "quick-answer", "model_id": modelID, "kb_selection_mode": "selected", "knowledge_bases": []string{kbID},
		},
	}, http.StatusCreated)
	doJSON(t, client, http.MethodPost, base+"/api/v1/agents/"+agent.ID+"/im-channels", admin, map[string]any{
		"platform": "wecom", "mode": "websocket", "output_mode": "stream", "name": "Loopback acceptance",
		"credentials": map[string]string{"bot_id": accessLabBotID, "bot_secret": accessLabBotSecret, "ws_endpoint": lab.url},
	}, http.StatusOK, nil)
	select {
	case answer := <-lab.answer:
		require.Contains(t, answer, "Helios-7492")
		require.Contains(t, answer, base+"/platform/knowledge-bases/"+kbID+"?knowledge_id="+docID)
		require.NotContains(t, answer, "X-Amz-Signature")
		t.Log("WeCom loopback subscription, message retrieval, complete reply and authenticated document citation passed")
	case err := <-lab.errors:
		t.Fatal(err)
	case <-time.After(40 * time.Second):
		t.Fatal("WeCom loopback did not receive a final reply")
	}
}

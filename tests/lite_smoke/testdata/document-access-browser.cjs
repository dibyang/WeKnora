const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require('playwright-core');

const [origin, tenant, edit, read, hidden, editableDocument, hiddenDocument, qaSession, password, firstUse, autoUse, evidencePath, scenario] = process.argv.slice(2);
if (new URL(origin).hostname !== '127.0.0.1') throw Error('Loopback fixture required');
if (path.basename(evidencePath) !== 'document-link-evidence.json') throw Error('Isolated evidence fixture required');

async function authenticate(user) {
  const post = async (route, data, token) => {
    const response = await fetch(`${origin}/api/v1/auth/${route}`, {
      method: 'POST', headers: { 'Content-Type': 'application/json', ...(token && { Authorization: `Bearer ${token}` }) },
      body: JSON.stringify(data),
    });
    assert.equal(response.status, 200, `fixture ${route} response`);
    return response.json();
  };
  const session = await post('login', { email: `${user}@example.com`, password });
  return Number(session.active_tenant.id) === Number(tenant) ? session :
    post('switch-tenant', { tenant_id: Number(tenant), refresh_token: session.refresh_token }, session.token);
}

async function startPage(browser, user) {
  const session = await authenticate(user);
  const context = await browser.newContext({ locale: 'zh-CN' });
  await context.route('**/*', route => new URL(route.request().url()).origin === origin ? route.continue() : route.abort());
  await context.addInitScript(login => {
    localStorage.setItem('weknora_user', JSON.stringify(login.user));
    localStorage.setItem('weknora_tenant', JSON.stringify(login.active_tenant));
    localStorage.setItem('weknora_token', login.token);
    localStorage.setItem('weknora_refresh_token', login.refresh_token);
    localStorage.setItem('weknora_memberships', JSON.stringify(login.memberships));
  }, session);
  const page = await context.newPage();
  page.setDefaultTimeout(12000);
  await page.addLocatorHandler(page.locator('.guide'), guide => guide.locator('.guide__close').click());
  return page;
}

async function run() {
  const executablePath = process.env.WEKNORA_ACCESS_LAB_CHROME;
  const browser = await chromium.launch({ ...(executablePath ? { executablePath } : { channel: 'chrome' }), headless: true, timeout: 15000 });
  try {
    const page = await startPage(browser, 'access-admin');
    await page.goto(`${origin}/platform/settings?section=members`);
    const groupSettings = page.locator('.members-header-actions').getByRole('button', { name: /^(权限组|Access groups)$/ });
    await groupSettings.press('Enter');
    const groupDialog = page.locator('.t-dialog:visible').filter({ has: page.locator('.access-group-nav') });
    const groupNav = groupDialog.locator('.access-group-nav');
    const groupName = groupDialog.getByPlaceholder(/^(组名|Group name)$/);
    const saveMembers = groupDialog.getByRole('button', { name: /^(保存成员|Save members)$/ });
    const groupSaved = groupDialog.getByText(/权限组已保存|Access group saved/);
    const temporaryGroup = 'Document access browser group';
    await groupNav.getByRole('button', { name: /^(新建组|New group)$/ }).click();
    assert.equal(await saveMembers.isEnabled(), false);
    await groupName.fill(temporaryGroup);
    await groupDialog.getByText('access-viewer', { exact: true }).click();
    assert.ok(await groupDialog.getByRole('checkbox', { name: 'access-viewer', exact: true }).isChecked());
    await saveMembers.click();
    await groupSaved.waitFor();
    await groupNav.getByText(temporaryGroup, { exact: true }).waitFor();

    await groupName.fill('Unsaved group name');
    await groupDialog.getByRole('button', { name: /^(关闭|Close)$/ }).click();
    await groupDialog.waitFor({ state: 'hidden' });
    await groupSettings.click();
    await groupNav.getByText(temporaryGroup, { exact: true }).click();
    assert.equal(await groupName.inputValue(), temporaryGroup);
    await groupDialog.getByText('access-contributor', { exact: true }).click();
    assert.ok(await groupDialog.getByRole('checkbox', { name: 'access-contributor', exact: true }).isChecked());
    await saveMembers.click();
    await groupSaved.waitFor();
    const deleteGroupButton = groupDialog.getByRole('button', { name: /^(删除组|Delete group)$/ });
    const deleteGroupDialog = page.locator('.t-dialog:visible').filter({ hasText: /使用该组的所有知识库|all knowledge bases that use this group/ });
    await deleteGroupButton.click();
    await deleteGroupDialog.getByRole('button', { name: /^(返回|Back)$/ }).click();
    await groupNav.getByText(temporaryGroup, { exact: true }).waitFor();
    await deleteGroupButton.click();
    await deleteGroupDialog.getByRole('button', { name: /^(删除权限组|Delete access group)$/ }).click();
    await groupNav.getByText(temporaryGroup, { exact: true }).waitFor({ state: 'hidden' });
    console.log('Group management: keyboard entry, create, edit members, discard, cancel deletion, and delete');

    const libraryURL = id => `${origin}/platform/knowledge-bases/${id}`;
    const openAccess = () => page.getByRole('button', { name: /^(文档权限|Document access)$/ }).click();
    const dialog = page.locator('.t-dialog:visible').filter({ hasText: /文档权限|Document access/ });
    const form = dialog.locator('.document-access-form');
    const back = dialog.getByRole('button', { name: /^(返回知识库|取消修改|Back to library|Discard changes)$/ });
    const enable = async () => {
      const submitted = page.waitForResponse(response =>
        response.request().method() === 'PUT' && response.url().endsWith('/document-access'));
      await dialog.getByRole('button', { name: /^(启用权限组限制|Enable group restrictions)$/ }).click();
      return (await (await submitted).json()).data;
    };
    const addEditors = async () => {
      await form.locator('.access-options').click();
      await page.locator('.t-select-option').filter({ hasText: 'Project custom editors' }).click();
    };
    if (scenario === 'immediate') {
      await page.goto(libraryURL(firstUse));
      await openAccess();
      await addEditors();
      assert.equal((await enable()).state, 'restricted');
      await form.getByText(/^(按权限组访问|Access follows permission groups)$/).waitFor();
      await dialog.getByText(/^(访问限制已启用|Access restrictions enabled)$/).waitFor();
      assert.equal(await dialog.getByRole('button', { name: /撤回启用申请|Withdraw enable request/ }).count(), 0);
      await back.click();
      await dialog.waitFor({ state: 'hidden' });
      await openAccess();
      await form.getByText(/^(按权限组访问|Access follows permission groups)$/).waitFor();
      console.log('Immediate browser: a single click activates access and the saved mode persists after reopening');
      return;
    }
    await page.goto(libraryURL(edit));
    const groupsEndpoint = `${origin}/api/v1/document-access/groups`;
    await page.route(groupsEndpoint, route => route.fulfill({ status: 500, json: { error: 'Fixture load failure' } }), { times: 1 });
    await openAccess();
    const retry = page.getByRole('button', { name: /重新加载|Retry/ });
    await retry.waitFor();
    assert.equal(await dialog.getByRole('button', { name: /保存权限|Save permissions/ }).count(), 0);
    await retry.click();
    await form.locator('.access-grant-row').filter({ hasText: 'Project custom editors' }).waitFor();
    await form.getByRole('heading', { name: /目前谁能访问|Who can access now/ }).waitFor();
    assert.equal(await form.locator('.access-options').count(), 0);
    await dialog.getByText(/查看成员|View members/).click();
    await dialog.getByText(/access-viewer.*(编辑|Editor)/).waitFor();
    await dialog.getByText(/access-admin.*(管理员|Administrator)/).waitFor();
    await form.locator('.access-grant-row').filter({ hasText: 'Project custom editors' })
      .getByRole('button', { name: /移除此库授权|Remove grant/ }).click();
    await form.getByRole('heading', { name: /保存后谁能访问|Who can access after saving/ }).waitFor();
    await form.locator('.access-options').waitFor();
    await dialog.getByText(/access-viewer/).waitFor({ state: 'hidden' });
    console.log('A-06 browser: failed loading prevents save, retry works, and member impact updates in the preview');

    await page.goto(libraryURL(firstUse));
    await openAccess();
    await form.getByRole('heading', { name: /启用后谁能访问|Who can access after enabling/ }).waitFor();
    await form.getByText(/只有本空间管理员。|Workspace admins only\./, { exact: true }).waitFor();
    await addEditors();
    await form.getByText(/所选权限组的成员和本空间管理员|Members of the selected groups and workspace admins/).waitFor();
    // Allow the empty-library guide enough time to open if it was not paused.
    await page.waitForTimeout(800);
    assert.equal(await page.locator('.guide:visible').count(), 0);
    let writes = 0;
    page.on('request', request => {
      if (request.method() === 'PUT' && request.url().endsWith('/document-access')) writes++;
    });
    await back.click();
    await dialog.waitFor({ state: 'hidden' });
    await openAccess();
    await form.getByText(/按空间权限访问|Access follows workspace permissions/).first().waitFor();
    assert.equal(writes, 0);
    assert.equal(await form.locator('.access-grant-row').count(), 0);
    await dialog.getByRole('button', { name: /^(启用权限组限制|Enable group restrictions)$/ }).click();
    await page.getByRole('button', { name: /^(返回选择权限组|Back to group selection)$/ }).click();
    assert.equal(writes, 0);
    await addEditors();
    const preparation = await enable();
    assert.equal(preparation.link_check.status, 'needs_ops');
    await form.getByText(/限制尚未启用|Restrictions are not active/, { exact: true }).waitFor();
    assert.equal(await form.getByText(/需要运维处理|Storage administrator action required/).count(), 0);
    assert.equal(await form.getByRole('checkbox').count(), 0);
    assert.equal(await dialog.getByRole('button', { name: /启用权限组限制|Enable group restrictions|重新检查|Check again/ }).count(), 0);
    await back.click();
    await dialog.waitFor({ state: 'hidden' });
    await openAccess();
    await form.getByText(/限制尚未启用|Restrictions are not active/, { exact: true }).waitFor();
    const withdraw = /^(撤回启用申请|Withdraw enable request)$/;
    await form.getByRole('button', { name: withdraw }).click();
    const keepWaiting = page.getByRole('button', { name: /继续等待|Keep waiting/ });
    await keepWaiting.click();
    await keepWaiting.waitFor({ state: 'hidden' });
    assert.equal(writes, 1);
    await form.getByRole('button', { name: withdraw }).click();
    await page.locator('.t-dialog:visible').filter({ hasText: /撤回后将停止本次启用|Withdrawing stops this request/ })
      .getByRole('button', { name: withdraw }).click();
    await dialog.getByText(/已撤回启用申请|Enable request withdrawn/).waitFor();
    assert.equal(writes, 2);
    const resubmitted = await enable();
    assert.equal(resubmitted.state, 'preparing');
    console.log('A-04 browser: returning leaves an unsubmitted draft unchanged and preserves an enable request already submitted');
    const proof = JSON.parse(await fs.readFile(evidencePath, 'utf8'));
    proof[firstUse] = { cutover_started_at: resubmitted.cutover_started_at, all_links_invalid_at: new Date(Date.now() + 8500).toISOString() };
    await fs.writeFile(evidencePath + '.browser', JSON.stringify(proof), { mode: 0o644 });
    await fs.rename(evidencePath + '.browser', evidencePath);
    await form.getByText(/等待旧文件链接过期|Waiting for old file links to expire/).waitFor();
    await dialog.getByText(/访问限制已启用|Access restrictions enabled/).waitFor();
    console.log('A-04 browser: one click, generic pending state, known expiry, and automatic enable after expiry');

    await page.goto(libraryURL(autoUse));
    await openAccess();
    await addEditors();
    assert.equal((await enable()).state, 'restricted');
    await dialog.getByText(/访问限制已启用|Access restrictions enabled/).waitFor();
    await form.locator('.access-grant-row .t-select').click();
    await page.locator('.t-select-option').getByText(/^(编辑|Editor)$/).click();
    await dialog.getByRole('button', { name: /保存权限|Save permissions/ }).click();
    await dialog.getByText(/授权已保存|Access grants saved/).waitFor();
    const admin = await authenticate('access-admin');
    const accessEndpoint = `${origin}/api/v1/knowledge-bases/${autoUse}/document-access`;
    const adminHeaders = { 'Content-Type': 'application/json', Authorization: `Bearer ${admin.token}` };
    const staleSave = await fetch(accessEndpoint, {
      method: 'PUT', headers: adminHeaders,
      body: JSON.stringify({ state: 'space', expected_state: 'space', grants: [] }),
    });
    assert.equal(staleSave.status, 409);
    const afterStaleSave = await fetch(accessEndpoint, { headers: adminHeaders });
    const unchanged = (await afterStaleSave.json()).data;
    assert.equal(unchanged.state, 'restricted');
    assert.equal(unchanged.grants[0].role, 'editor');
    const restore = /^(改回空间权限|Use workspace permissions)$/;
    await form.getByRole('button', { name: restore }).click();
    const keepRestrictions = page.getByRole('button', { name: /保留权限组限制|Keep group restrictions/ });
    await keepRestrictions.click();
    await keepRestrictions.waitFor({ state: 'hidden' });
    await form.getByRole('button', { name: restore }).click();
    await page.locator('.t-dialog:visible').filter({ hasText: /此库文档将按空间权限访问|Documents will follow workspace permissions/ })
      .getByRole('button', { name: restore }).click();
    await dialog.getByText(/已改回空间权限|Workspace permissions restored/).waitFor();
    console.log('A-04/A-06 browser: verified links enable on the first click; daily changes save in the same dialog');

    const saveDraft = dialog.getByRole('button', { name: /^(保存授权|Save grants)$/ });
    const remove = () => form.getByRole('button', { name: /^(移除此库授权|Remove grant)$/ }).click();
    const savedDraft = dialog.getByText(/授权已保存，仍按空间权限访问|Grants saved\. Workspace permissions still apply/);
    const saveDraftRequest = async expectedStatus => {
      const result = page.waitForResponse(response =>
        response.request().method() === 'PUT' && response.url() === accessEndpoint);
      await saveDraft.click();
      const response = await result;
      assert.equal(response.status(), expectedStatus);
      return response;
    };
    await remove();
    await saveDraft.waitFor();
    assert.equal(await dialog.getByText(/已改回空间权限|Workspace permissions restored/).count(), 0);
    await page.setViewportSize({ width: 390, height: 800 });
    let previousBounds;
    for (const action of [back, saveDraft, dialog.getByRole('button', { name: /^(启用权限组限制|Enable group restrictions)$/ })]) {
      const bounds = await action.boundingBox();
      assert.ok(bounds && bounds.x >= 0 && bounds.x + bounds.width <= 391, 'Permission dialog actions fit the narrow viewport');
      if (previousBounds && bounds.y > previousBounds.y + 1) {
        assert.ok(bounds.y - previousBounds.y - previousBounds.height >= 7, 'Wrapped actions have vertical spacing');
      }
      previousBounds = bounds;
    }
    await dialog.getByRole('button', { name: /^(取消修改|Discard changes)$/ }).click();
    await dialog.waitFor({ state: 'hidden' });
    await page.setViewportSize({ width: 1280, height: 720 });
    await openAccess();
    await form.locator('.access-grant-row').waitFor();
    assert.equal(await saveDraft.count(), 0);

    await remove();
    await page.route(accessEndpoint, route => route.request().method() === 'PUT'
      ? route.fulfill({ status: 500, json: { error: 'Fixture save failure' } })
      : route.continue(), { times: 1 });
    await saveDraftRequest(500);
    await dialog.getByRole('alert').waitFor();
    assert.equal(await form.locator('.access-grant-row').count(), 0);
    const removed = (await (await saveDraftRequest(200)).json()).data;
    assert.equal(removed.state, 'space');
    assert.equal(removed.grants?.length ?? 0, 0);
    await savedDraft.waitFor();
    await back.click();
    await dialog.waitFor({ state: 'hidden' });
    await openAccess();
    await form.getByText(/尚未添加权限组|No groups selected/).waitFor();

    await addEditors();
    await form.locator('.access-grant-row .t-select').click();
    await page.locator('.t-select-option').getByText(/^(编辑＋下载原件|Editor \+ original downloads)$/).click();
    const added = (await (await saveDraftRequest(200)).json()).data;
    assert.equal(added.state, 'space');
    assert.equal(added.grants[0].role, 'editor_download');
    await savedDraft.waitFor();
    await back.click();
    await dialog.waitFor({ state: 'hidden' });
    await openAccess();
    await form.locator('.access-grant-row').filter({ hasText: 'Project custom editors' }).waitFor();
    assert.equal((await enable()).state, 'restricted');
    await remove();
    const saveRestricted = dialog.getByRole('button', { name: /^(保存权限|Save permissions)$/ });
    await saveRestricted.click();
    await page.getByRole('button', { name: /^(返回选择权限组|Back to group selection)$/ }).click();
    await saveRestricted.click();
    await page.getByRole('button', { name: /^(保存为仅管理员可访问|Save admin-only access)$/ }).click();
    await dialog.getByText(/授权已保存|Access grants saved/).waitFor();
    await addEditors();
    await saveRestricted.click();
    await dialog.getByText(/授权已保存|Access grants saved/).waitFor();
    console.log('Grant workflow: persistence, cancellation, failure retry, stale-state rejection, activation, removal, and adding back');
    await page.goto(libraryURL(edit));
    await openAccess();
    const editorRow = form.locator('.access-grant-row').filter({ hasText: 'Project custom editors' });
    await editorRow.locator('.t-select').click();
    await page.locator('.t-select-option').getByText(/^(编辑＋下载原件|Editor \+ original downloads)$/).click();
    await dialog.getByRole('button', { name: /保存权限|Save permissions/ }).click();
    await dialog.getByText(/授权已保存|Access grants saved/).waitFor();
    await page.context().close();

    const viewer = await startPage(browser, 'access-viewer');
    await viewer.goto(libraryURL(edit));
    await viewer.locator('.doc-filter-actions').waitFor();
    await viewer.getByText(/^viewer-edit(?:\.md)?$/).first().waitFor();
    assert.equal(await viewer.getByRole('button', { name: /^(文档权限|Document access)$/ }).count(), 0);
    await viewer.goto(libraryURL(read));
    await viewer.getByText(/^read(?:\.md)?$/).first().waitFor();
    assert.equal(await viewer.locator('.doc-filter-actions').count(), 0);
    await viewer.goto(`${origin}/platform/knowledge-bases`);
    await viewer.getByText('Access lab read', { exact: true }).first().waitFor();
    assert.equal(await viewer.getByText('Access lab hidden', { exact: true }).count(), 0);
    console.log('A-01/A-02/A-07 browser: edit actions only on authorized library and hidden library absent');

    await viewer.goto(`${libraryURL(edit)}?knowledge_id=${editableDocument}`);
    await viewer.locator('.doc-drawer-body').getByText(/Helios-7492 access-scope sample edit/).first().waitFor();
    const original = viewer.waitForResponse(response => response.url().endsWith(`/api/v1/knowledge/${editableDocument}/download`));
    await viewer.locator('.doc-drawer-header').locator('button[title="下载"], button[title="Download"]').click();
    assert.equal((await original).status(), 200);
    console.log('A-10 browser: the selected download editor can download an original using the document drawer');
    const denied = viewer.waitForResponse(response => response.url().endsWith(`/api/v1/knowledge-bases/${hidden}`));
    await viewer.goto(`${libraryURL(hidden)}?knowledge_id=${hiddenDocument}`);
    assert.equal((await denied).status(), 404);
    assert.equal(await viewer.locator('.doc-drawer-body').getByText(/sample hidden/).count(), 0);
    console.log('A-04 browser: the citation URL opens authorized text and denies the hidden library');
    await viewer.context().close();

    const chat = await startPage(browser, 'access-contributor');
    await chat.goto(`${origin}/platform/chat/${qaSession}`);
    await chat.getByText(/Helios-7492 configures WeKnora Lite/).last().waitFor();
    const timeline = chat.locator('.tree-root-expand');
    if (await timeline.count()) await timeline.first().click();
    const referenceTrigger = chat.locator('.has-reference-trigger:visible, .refer_header:visible').first();
    await referenceTrigger.click();
    const card = chat.locator('.reference-item--document').filter({ hasText: 'hidden' });
    await card.first().waitFor();
    assert.equal(await card.locator('.reference-item__snippet').count(), 0);
    await card.locator('button.reference-item__open').first().click();
    const panel = chat.locator('.reference-source');
    await panel.getByText(/你已无权访问此内容|no longer have access|do not have permission/i).first().waitFor();
    assert.equal(await panel.locator('.reference-source__quote').count(), 0);
    console.log('A-04 browser: the previous answer remains readable, and the reference panel hides the denied document passage');
  } finally {
    await browser.close();
  }
}

run().catch(error => { console.error(error.message); process.exitCode = 1; });

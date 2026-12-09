(() => {
  "use strict";
  const $ = id => document.getElementById(id);
  const plugin = "cliproxyapi-codex-aeon-provider";
  const resource = "/v0/resource/plugins/" + plugin + "/ui";
  const api = "/v0/management/plugins/" + plugin + "/bindings";
  const credentials = "/v8/management/credentials";
  const prefix = location.pathname.slice(0, -resource.length);
  const messages = {
    invalid_selection: "账号选择无效，请刷新列表。",
    inventory_failed: "无法读取 CPA 凭据列表，请刷新或检查插件是否已启用。",
    source_missing: "这个账号不在当前 CPA 实例中，请刷新列表。",
    source_disabled: "原 Codex 账号已停用，请先在 CPA 认证文件中启用。",
    source_unavailable: "原 Codex 账号暂不可用或正在冷却。",
    not_file_oauth: "仅支持本机文件型 Codex OAuth 登录。",
    source_transport: "此账号使用了不支持的独立代理、WebSocket 或自定义上游配置。",
    source_priority: "原 Codex 凭据的 priority 不是 CPA 支持的数字或整数字符串。",
    source_policy: "此 Codex 凭据含当前版本不支持的字段或策略；请使用普通 Codex OAuth 凭据。",
    source_siwc: "此凭据使用嵌套 SIWC 身份，请选择标准 Codex OAuth 登录。",
    source_expiry: "原 Codex 登录已过期或有效期无效，请在 CPA 中刷新原账号。",
    invalid_source: "CPA 无法确认此账号的文件身份。",
    auth_failure: "无法验证此 Codex 凭据，请检查原账号的状态、身份与有效期。",
    incomplete_inventory: "有绑定无法读取。为避免重复创建，请先在 CPA 认证文件中检查这些绑定。",
    filename_conflict: "绑定文件名发生冲突，请重新操作。",
    save_unconfirmed: "CPA 未确认保存结果。请先刷新列表，不要直接重复创建。",
    no_active_binding: "没有有效的 Aeon 绑定，请先绑定或启用。"
  };
  // localStorage is origin-scoped; include the base path for multiple CPA instances behind one origin.
  const storageKey = plugin + ":management-login:v1:" + prefix;
  let key = "", busy = false, controller = null;

  function readSavedKey() {
    try { return window.localStorage.getItem(storageKey) || ""; } catch { return ""; }
  }
  function setSavedKey(value) {
    try {
      if (value) window.localStorage.setItem(storageKey, value);
      else window.localStorage.removeItem(storageKey);
      $("forget").hidden = !value;
      return true;
    } catch { return false; }
  }

  function notice(text, warn = false) {
    $("notice").textContent = text;
    $("notice").classList.toggle("warn", warn);
    $("notice").hidden = !text;
  }
  function clearSession() {
    key = "";
    $("key").value = "";
    $("remember").checked = false;
    $("dashboard").hidden = true;
    $("login").hidden = false;
    $("models").hidden = true;
    for (const id of ["sources", "bindings", "model-list", "model-info"]) $(id).replaceChildren();
  }
  const allowed = (location.protocol === "https:" ||
    location.protocol === "http:" && ["localhost", "127.0.0.1", "[::1]"].includes(location.hostname)) &&
    location.pathname.endsWith(resource);
  if (!allowed) {
    $("login-controls").disabled = true;
    notice("请使用 HTTPS 或本机回环地址打开 CPA 提供的插件页面。当前地址不能提交管理密钥。", true);
    return;
  }

  function el(tag, text, cls) {
    const node = document.createElement(tag);
    if (text !== undefined) node.textContent = text;
    if (cls) node.className = cls;
    return node;
  }
  function button(label, action, primary = false) {
    const node = el("button", label, primary ? "primary" : "");
    node.type = "button";
    node.addEventListener("click", () => run(action));
    return node;
  }
  async function request(path, method = "GET", body = null, query = null) {
    const url = new URL(location.origin);
    url.pathname = prefix + path;
    if (query) url.search = new URLSearchParams(query);
    const headers = {Authorization: "Bearer " + key, Accept: "application/json"};
    if (body !== null) headers["Content-Type"] = "application/json";
    const res = await fetch(url, {method, headers, body: body === null ? null : JSON.stringify(body),
      credentials: "omit", mode: "same-origin", redirect: "error", cache: "no-store", signal: controller.signal});
    const data = await res.json().catch(() => null);
    if (!res.ok) {
      if (res.status === 401) {
        const removed = readSavedKey() !== key || setSavedKey("");
        clearSession();
        throw Error(removed ? "管理密钥无效，请重新输入 CPA 管理密钥。" : "管理密钥无效，浏览器未允许清除已保存的登录，请清除本站数据。");
      }
      if (res.status === 403) throw Error("CPA 拒绝了管理请求，请检查远程管理权限。");
      if (data?.error === "discovery_failed") {
        const status = Number(data.upstream_status);
        const next = {401: "请在 CPA 中刷新原 Codex 登录。", 403: "云端拒绝了此账号的模型目录请求；绑定不会授予新的上游权限。", 429: "该账号的请求受到限流，请稍后重试。"};
        throw Error("云端模型发现失败（HTTP " + status + "）。" + (next[status] || "请检查网络和上游服务状态。"));
      }
      throw Error(messages[data?.error] || "请求失败（HTTP " + res.status + "），请刷新页面或检查 CPA 日志。");
    }
    if (!data) throw Error("CPA 返回的不是管理 API 数据，请检查反向代理路径。");
    return data;
  }
  async function run(action) {
    if (busy) return;
    busy = true;
    controller = new AbortController();
    $("controls").disabled = $("login-controls").disabled = true;
    const timeout = setTimeout(() => controller?.abort(), 30000);
    try { await action(); }
    catch (e) {
      if ($("dashboard").hidden) key = "";
      notice(e.name === "AbortError" ? "请求未完成，请刷新确认当前状态。" :
        e instanceof TypeError ? "无法连接同源 CPA 管理服务，请检查网络或代理后刷新。" : e.message, true);
    }
    finally {
      clearTimeout(timeout); controller = null; busy = false;
      $("controls").disabled = $("login-controls").disabled = false;
    }
  }
  function row(name, hint) {
    const r = el("div", undefined, "row");
    const details = el("div", undefined, "details");
    details.append(el("strong", name), el("span", hint));
    const actions = el("div", undefined, "actions");
    r.append(details, actions);
    return [r, actions];
  }
  async function showModels(b, source, waitForRegistration = false) {
    $("models").hidden = false;
    $("model-list").replaceChildren();
    $("model-info").textContent = "正在查询 CPA 已注册的模型…";
    // Only poll CPA's local registry after a bind, never the cloud diagnostic.
    let ids = [];
    for (const delay of waitForRegistration ? [0, 300, 700, 1500] : [0]) {
      if (delay) await new Promise(resolve => setTimeout(resolve, delay));
      controller.signal.throwIfAborted();
      const result = await request(credentials + "/models", "GET", null, {name: b.name});
      if (!Array.isArray(result.models)) throw Error("未收到 CPA 模型列表，请检查管理端版本。");
      ids = result.models.map(m => m.id);
      if (ids.length) break;
    }
    $("model-list").replaceChildren(...ids.map(id => el("li", id)));
    $("model-info").textContent = ids.length ? source + " · CPA 已注册 " + ids.length + " 个模型。" :
      source + " · CPA 暂未注册模型。稍候再点「查看模型」，或点「检查上游」区分上游权限和注册问题。";
    $("models").scrollIntoView({block: "nearest"});
  }
  async function reload() {
    const data = await request(api);
    if (!Array.isArray(data.sources) || !Array.isArray(data.bindings)) throw Error("账号列表格式无效，请检查插件版本。");
    $("login").hidden = true; $("dashboard").hidden = false; $("models").hidden = true;
    $("sources").replaceChildren(); $("bindings").replaceChildren();
    $("source-count").textContent = String(data.sources.length);
    $("binding-count").textContent = String(data.bindings.length);
    if (!data.sources.length) $("sources").append(el("p", "未发现本机 Codex 登录。请在 CPA 的 OAuth 页面登录原生 Codex，然后回来刷新。", "empty"));
    if (!data.bindings.length) $("bindings").append(el("p", "还没有绑定。请在上方选择一个 Codex 账号。", "empty"));
    for (const s of data.sources) {
      const found = data.bindings.some(b => b.source_index === s.index);
      const [r, actions] = row(s.name, messages[s.issue] || (found ? "已经关联到 Aeon" : "原生 Codex 登录"));
      if (found || s.issue || data.incomplete) {
        actions.append(el("span", found ? "已绑定" : s.issue ? "不可绑定" : "待检查", "pill"));
      } else {
        actions.append(button("绑定到 Aeon", async () => {
          notice("正在为 " + s.name + " 创建绑定…");
          const saved = await request(api, "POST", {source_index: s.index});
          const updated = await reload();
          const b = updated.bindings.find(b => b.source_index === s.index && b.name === saved.name);
          if (!b) throw Error("CPA 已返回保存响应，但列表尚未确认绑定。请刷新列表。");
          notice((saved.created ? "绑定成功：" : "已存在绑定：") + s.name + "。原 Codex 凭据未更改。");
          if (b.manageable && !b.disabled) await showModels(b, s.name, true);
        }, true));
      }
      $("sources").append(r);
    }
    for (const b of data.bindings) {
      const s = data.sources.find(s => s.index === b.source_index);
      const title = s ? s.name : "原账号不可用或无法识别";
      const [r, actions] = row(title, b.name);
      actions.append(el("span", b.disabled ? "已停用" : "已绑定", "pill"));
      if (b.manageable) {
        actions.append(button("查看模型", async () => { notice(""); await showModels(b, title); }));
        if (!b.disabled && s) actions.append(button("检查上游", async () => {
          notice("正在查询该账号的云端模型目录，不会发起推理…");
          const d = await request(api + "/check", "POST", {source_index: b.source_index});
          notice("云端返回 " + d.live_model_count + " 个可用文本模型。下方显示 CPA 当前已注册的目录。");
          await showModels(b, title);
        }));
        actions.append(button(b.disabled ? "启用绑定" : "停用绑定", async () => {
          if (!b.disabled && !window.confirm("停用 " + title + " 的 Aeon 绑定？原 Codex 登录不会被停用。")) return;
          notice("正在修改 Aeon 绑定状态…");
          await request(credentials + "/status", "PATCH", {name: b.name, auth_index: b.index, disabled: !b.disabled});
          const updated = await reload();
          if (!updated.bindings.some(x => x.index === b.index && x.disabled === !b.disabled)) throw Error("状态尚未确认，请刷新列表。");
          notice(b.disabled ? "Aeon 绑定已启用。" : "Aeon 绑定已停用，原 Codex 登录未受影响。");
        }));
      }
      $("bindings").append(r);
    }
    if (data.incomplete) notice(messages.incomplete_inventory, true);
    return data;
  }
  async function login(candidate, remember, restoring = false) {
    if (!candidate) throw Error("请输入 CPA 管理密钥。");
    key = candidate;
    notice(restoring ? "正在验证已保存的登录…" : "正在连接管理中心…");
    const data = await reload(); // never save a key before the protected inventory request succeeds
    controller.signal.throwIfAborted();
    if (!restoring && (remember || readSavedKey()) && !setSavedKey(remember ? key : "")) {
      notice(remember ? "已连接，但浏览器不允许保存登录，本次仅使用内存。" : "已连接，但浏览器不允许移除旧登录，请清除本站数据。", true);
    } else if (!data.incomplete) notice("");
  }
  function forgetLogin() {
    const removed = setSavedKey("");
    clearSession();
    notice(removed ? "已退出，本设备不再记住此插件的登录。" : "已退出本页。浏览器未允许清除本地记录；若曾保存密钥，请清除本站数据。", !removed);
    $("key").focus();
  }
  $("connect").addEventListener("submit", e => {
    e.preventDefault();
    const candidate = $("key").value.trim(); $("key").value = "";
    run(() => login(candidate, $("remember").checked));
  });
  $("refresh").addEventListener("click", () => run(async () => { notice("正在刷新…"); if (!(await reload()).incomplete) notice("列表已更新。"); }));
  $("logout").addEventListener("click", forgetLogin);
  $("forget").addEventListener("click", forgetLogin);
  window.addEventListener("pageshow", () => {
    const saved = readSavedKey();
    $("forget").hidden = !saved;
    if (!saved || busy || key) return;
    $("remember").checked = true;
    run(() => login(saved, true, true)); // read-only validation; no automatic binding
  });
  window.addEventListener("pagehide", () => { controller?.abort(); clearSession(); notice(""); });
})();

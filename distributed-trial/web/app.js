"use strict";

const $ = (id) => document.getElementById(id);
const state = {
  token: "",
  connectionVersion: 0,
  admin: null,
  adminLoading: false,
  galleryLoading: false,
  galleryVersion: 0,
  connecting: false,
  submitting: false,
  pendingSubmission: null,
  quotaDirty: false,
  quotaBusy: false,
  visibilityBusy: false,
  visible: null,
  jobsFingerprint: "",
  jobActions: new Set(),
  artworks: new Map(),
  withdrawID: null,
};

const phaseLabels = {
  QUEUED: "排队中",
  GENERATING: "生成中",
  UPLOADING: "上传中",
  STORED: "已入库",
  REVIEWING: "后审中",
  COMPLETED: "已完成",
  FAILED: "执行失败",
  UNKNOWN: "结果待确认",
};

const statusLabels = {
  QUEUED: "排队中",
  PROCESSING: "处理中",
  PUBLISHED: "已发布",
  DENIED: "内容未通过",
  ERROR: "执行失败",
  UNKNOWN: "结果待确认",
  WITHDRAWN: "已撤展",
};

class APIError extends Error {
  constructor(message, status, code) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

function element(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = String(text);
  return node;
}

function message(node, text, tone = "info") {
  node.textContent = text;
  node.dataset.tone = tone;
  node.hidden = !text;
}

function announce(text, tone = "info") {
  message($("global-message"), text, tone);
}

function errorText(error) {
  if (error instanceof APIError) {
    return error.code ? `${error.code} · ${error.message}` : error.message;
  }
  if (error.name === "AbortError" || error.name === "TimeoutError") {
    return "请求超时，请检查节点连接后重试。";
  }
  return error.message || "网络请求失败，请检查节点连接。";
}

function clockText(value) {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "—" : date.toLocaleTimeString("zh-CN", { hour12: false });
}

// 管理 Token 只由管理请求带入请求头；公开签名与对象请求使用独立调用路径。
async function api(path, options = {}) {
  const headers = { Accept: "application/json" };
  const token = options.token ?? state.token;
  if (options.admin) headers.Authorization = `Bearer ${token}`;
  if (options.body !== undefined) headers["Content-Type"] = "application/json";
  if (options.idempotencyKey) headers["Idempotency-Key"] = options.idempotencyKey;
  const response = await fetch(path, {
    method: options.method || "GET",
    headers,
    credentials: "omit",
    cache: "no-store",
    body: options.body === undefined ? undefined : JSON.stringify(options.body),
    signal: options.signal ? AbortSignal.any([options.signal, AbortSignal.timeout(15000)]) : AbortSignal.timeout(15000),
  });
  const body = await response.json().catch(() => null);
  if (!response.ok) {
    throw new APIError(body?.message || `请求失败（HTTP ${response.status}）`, response.status, body?.code);
  }
  if (!body && response.status !== 204) throw new APIError("节点返回了无效的 JSON 响应。", response.status);
  return body;
}

function badge(text, tone = "neutral") {
  return element("span", `badge badge-${tone}`, text);
}

function renderConnection() {
  const connected = Boolean(state.token);
  $("admin-controls").hidden = !connected;
  $("jobs-panel").hidden = !connected;
  $("disconnect-button").hidden = !connected;
  $("admin-token").disabled = connected || state.connecting;
  $("connect-button").disabled = state.connecting || connected;
  $("connect-button").textContent = connected ? "已连接" : state.connecting ? "连接中…" : "连接管理台";
  $("auth-badge").textContent = connected ? "管理连接已建立" : "公开访问";
  $("auth-badge").className = connected ? "badge badge-success" : "badge badge-outline";
  renderSubmissionControls();
}

function disconnect() {
  state.token = "";
  state.connectionVersion += 1;
  state.admin = null;
  state.adminLoading = false;
  state.visible = null;
  state.quotaDirty = false;
  state.jobsFingerprint = "";
  state.withdrawID = null;
  $("withdraw-dialog").close();
  $("admin-token").value = "";
  $("job-list").replaceChildren();
  $("quota-limit").value = "";
  $("worker-status").textContent = "公开画廊可直接浏览，连接后开启管理操作。";
  renderConnection();
}

async function connect(event) {
  event.preventDefault();
  if (state.connecting || state.token) return;
  const token = $("admin-token").value.trim();
  if (!token) return;
  state.connecting = true;
  renderConnection();
  try {
    const data = await api("/api/admin/status", { admin: true, token });
    state.token = token;
    state.connectionVersion += 1;
    // 输入框随连接清空，后续仅使用闭包中的内存状态。
    $("admin-token").value = "";
    renderAdmin(data);
    announce("管理连接已建立，任务与配额正在自动同步。 ");
  } catch (error) {
    announce(errorText(error), "error");
  } finally {
    state.connecting = false;
    renderConnection();
  }
}

async function refreshAdmin() {
  if (!state.token || state.adminLoading) return;
  state.adminLoading = true;
  const version = state.connectionVersion;
  $("refresh-admin-button").disabled = true;
  try {
    const data = await api("/api/admin/status", { admin: true });
    if (version === state.connectionVersion && state.token) renderAdmin(data);
  } catch (error) {
    if (version !== state.connectionVersion) return;
    if (error.status === 401 || error.status === 403) {
      disconnect();
      announce("管理凭据已失效，请重新连接。", "error");
    } else {
      $("admin-updated").textContent = `同步失败 · ${errorText(error)} 下一轮自动重试。`;
    }
  } finally {
    if (version === state.connectionVersion) state.adminLoading = false;
    $("refresh-admin-button").disabled = false;
  }
}

function quotaText(value) {
  return value === null || value === undefined ? "∞" : String(value);
}

function renderAdmin(data) {
  state.admin = data;
  const quota = data.quota;
  if (quota) {
    $("quota-available").textContent = quotaText(quota.available);
    $("quota-remaining").textContent = quotaText(quota.remaining);
    $("quota-reserved").textContent = String(quota.reserved ?? 0);
    $("quota-notice").textContent = quota.notice || "API 有效图入库时消费一次；图库来源保留余额。";
    $("quota-version").textContent = `v${quota.version}`;
    if (!state.quotaDirty) $("quota-limit").value = quota.limit ?? "";
  }
  const worker = data.worker || {};
  $("worker-status").textContent = worker.ok ? "国内节点就绪 · 元数据连接正常" : `国内节点待恢复 · ${worker.message || "当前不可用"}`;
  if (worker.generationMode || worker.storageMode) {
    const generation = worker.generationMode === "huawei" ? "华为云真实生图" : worker.generationMode === "mock" ? "mock 模拟生图" : "以节点配置为准";
    const storage = worker.storageMode === "cos" ? "腾讯云 COS" : worker.storageMode === "mock" ? "mock 独立对象服务" : "以节点配置为准";
    $("mode-description").textContent = `当前节点：${generation} / ${storage}。mock 用于链路测试，真实服务以国内节点启动配置为准。`;
  }
  if (typeof data.visible === "boolean") state.visible = data.visible;
  if (state.visible === false) {
    state.galleryVersion += 1;
    clearArtworks();
  } else if (Array.isArray(data.jobs)) {
    const publishedIDs = new Set(data.jobs.filter((job) => job.status === "PUBLISHED").map((job) => job.id));
    for (const id of state.artworks.keys()) {
      if (!publishedIDs.has(id)) {
        state.galleryVersion += 1;
        removeArtwork(id);
      }
    }
  }
  renderVisibility();
  renderJobs(Array.isArray(data.jobs) ? data.jobs : []);
  $("admin-updated").textContent = `最近同步 ${clockText(Date.now())} · 每 3 秒自动同步`;
  renderQuotaControls();
}

function renderQuotaControls() {
  $("quota-limit").disabled = state.quotaBusy;
  $("save-quota-button").disabled = state.quotaBusy || !state.admin?.quota;
  $("reset-quota-button").disabled = state.quotaBusy || !state.admin?.quota;
}

async function changeQuota(reset) {
  if (!state.token || state.quotaBusy || !state.admin?.quota) return;
  const body = { expectedVersion: state.admin.quota.version };
  if (!reset) {
    const raw = $("quota-limit").value.trim();
    body.limit = raw === "" ? null : Number(raw);
    if (body.limit !== null && (!Number.isInteger(body.limit) || body.limit < 0 || body.limit > 1000000000)) {
      announce("额度请输入 0–1,000,000,000 的整数，留空表示无限制。", "error");
      return;
    }
  }
  state.quotaBusy = true;
  renderQuotaControls();
  try {
    await api(reset ? "/api/admin/quota/reset" : "/api/admin/quota", { admin: true, method: reset ? "POST" : "PUT", body });
    state.quotaDirty = false;
    announce(reset ? "当前额度已重置补满，处理中预占继续保留。" : "配额已保存。额度值变化时余额已补满。 ");
    await refreshAdmin();
  } catch (error) {
    announce(errorText(error), "error");
    if (error.status === 409) await refreshAdmin();
  } finally {
    state.quotaBusy = false;
    renderQuotaControls();
  }
}

function renderVisibility() {
  $("visibility-status").textContent = state.visible === null ? "状态由管理操作确认" : state.visible ? "当前开放" : "当前隐藏";
  $("show-gallery-button").disabled = state.visibilityBusy || state.visible === true;
  $("hide-gallery-button").disabled = state.visibilityBusy || state.visible === false;
}

async function changeVisibility(visible) {
  if (!state.token || state.visibilityBusy) return;
  state.visibilityBusy = true;
  renderVisibility();
  try {
    await api("/api/admin/visibility", { admin: true, method: "PUT", body: { visible } });
    state.galleryVersion += 1;
    state.visible = visible;
    announce(visible ? "公开画廊已开放。" : "公开画廊已隐藏。已签发链接按有效期到期。 ");
    if (!visible) clearArtworks();
    await Promise.allSettled([refreshAdmin(), refreshGallery()]);
  } catch (error) {
    announce(errorText(error), "error");
  } finally {
    state.visibilityBusy = false;
    renderVisibility();
  }
}

function renderSubmissionControls() {
  $("generation-fields").disabled = !state.token || state.submitting || Boolean(state.pendingSubmission);
  $("generate-button").textContent = state.submitting ? "提交中…" : "提交一次创作 →";
  $("retry-submit-button").hidden = !state.pendingSubmission;
  $("retry-submit-button").disabled = state.submitting || !state.token;
}

function newIdempotencyKey() {
  if (crypto.randomUUID) return crypto.randomUUID();
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (value) => value.toString(16).padStart(2, "0")).join("");
}

function updatePromptCount() {
  const prompt = $("prompt").value.trim();
  const style = $("style-prompt").value.trim();
  // 与主节点的 Unicode 字符计数及画风拼接规则保持一致。
  const count = Array.from(style ? `${prompt}\n画风：${style}` : prompt).length;
  const invalid = count > 800;
  $("prompt-count").textContent = `完整绘图提示词 ${count} / 800 字${style ? " · 含画风前缀" : ""}`;
  $("prompt-count").dataset.tone = invalid ? "error" : "info";
  $("prompt").setCustomValidity(invalid ? "创作描述与画风合计最多 800 个字符，请精简后提交。" : !prompt && $("prompt").value ? "请输入创作描述。" : "");
}

async function submitGeneration(event) {
  event?.preventDefault();
  if (!state.token || state.submitting) return;
  if (!state.pendingSubmission) {
    updatePromptCount();
    if (!$("generate-form").reportValidity()) return;
    const prompt = $("prompt").value.trim();
    if (!prompt) return;
    state.pendingSubmission = {
      key: newIdempotencyKey(),
      body: { prompt, stylePrompt: $("style-prompt").value.trim(), source: $("source").value },
    };
  }
  state.submitting = true;
  renderSubmissionControls();
  message($("submission-status"), "正在提交，重复确认会复用同一幂等键。 ");
  try {
    const job = await api("/api/jobs", { admin: true, method: "POST", body: state.pendingSubmission.body, idempotencyKey: state.pendingSubmission.key });
    state.pendingSubmission = null;
    message($("submission-status"), `任务已受理 · ${job.id}。请在任务流水查看进度。`);
    await refreshAdmin();
  } catch (error) {
    // 网络中断和服务端故障可能发生在受理后，保留原始请求与幂等键供确认。
    const uncertain = !(error instanceof APIError) || error.status >= 500 || error.status === 408;
    if (!uncertain) state.pendingSubmission = null;
    const suffix = uncertain ? " 请求结果待确认，请使用下方按钮确认同一次提交。" : "";
    message($("submission-status"), `${errorText(error)}${suffix}`, "error");
  } finally {
    state.submitting = false;
    renderSubmissionControls();
  }
}

function renderStages(job) {
  const stages = element("div", "job-stages");
  const items = ["排队", "生图", "上传", "后审", "完成"];
  const index = { QUEUED: 0, GENERATING: 1, UPLOADING: 2, STORED: 3, REVIEWING: 3, COMPLETED: 4 }[job.phase];
  items.forEach((text, position) => {
    if (position) stages.append(element("span", "job-stage-arrow", "›"));
    const item = element("span", "job-stage", text);
    item.dataset.state = position === index ? "current" : position < index ? "done" : "pending";
    stages.append(item);
  });
  return stages;
}

function renderJobs(jobs) {
  const fingerprint = JSON.stringify([jobs, Array.from(state.jobActions)]);
  if (fingerprint === state.jobsFingerprint) return;
  state.jobsFingerprint = fingerprint;
  $("job-count").textContent = String(jobs.length);
  $("jobs-empty").hidden = jobs.length > 0;
  const fragment = document.createDocumentFragment();
  const sorted = [...jobs].sort((a, b) => new Date(b.createdAt) - new Date(a.createdAt));
  for (const job of sorted) {
    const card = element("article", "job-card");
    card.dataset.jobId = job.id;
    card.dataset.testid = "job-card";
    const top = element("div", "job-top");
    const tone = job.status === "PUBLISHED" ? "success" : ["ERROR", "DENIED"].includes(job.status) ? "error" : ["UNKNOWN", "WITHDRAWN"].includes(job.status) ? "warning" : "neutral";
    const status = badge(statusLabels[job.status] || job.status, tone);
    status.dataset.testid = "job-status";
    top.append(element("span", "job-id", job.id), status);
    card.append(top, element("p", "job-title", job.prompt || "未填写描述"), renderStages(job));
    const meta = element("div", "job-meta");
    meta.append(element("span", "", job.source === "FALLBACK" ? "来源 · 灵感盲盒" : "来源 · AI"), element("span", "", `阶段 · ${phaseLabels[job.phase] || job.phase || "待同步"}`), element("span", "", `更新 ${clockText(job.updatedAt)}`));
    card.append(meta);
    for (const [text, error] of [[job.notice, false], [job.error ? `${job.error.code || "ERROR"} · ${job.error.message || "任务执行失败"}` : "", true], [job.withdrawalReason ? `撤展原因 · ${job.withdrawalReason}` : "", false], [job.review ? `后审 · ${{ PASS: "通过", DENIED: "未通过", SKIPPED: "按配置跳过", ERROR: "执行失败" }[job.review.verdict] || job.review.verdict}${job.review.reason ? ` · ${job.review.reason}` : ""}` : "", job.review?.verdict === "ERROR"]]) {
      if (!text) continue;
      const detail = element("p", "job-detail", text);
      if (error) detail.dataset.tone = "error";
      card.append(detail);
    }
    if (job.status === "UNKNOWN") card.append(element("p", "job-detail", "保留本次任务并等待节点确认，可继续刷新状态。"));
    const actions = element("div", "job-actions");
    const addAction = (text, action, handler) => {
      const button = element("button", "button button-small button-ghost", text);
      button.type = "button";
      button.dataset.testid = action;
      button.disabled = state.jobActions.has(job.id);
      button.addEventListener("click", handler);
      actions.append(button);
    };
    if (job.status === "PUBLISHED") addAction("撤展", "withdraw", () => openWithdraw(job.id));
    if (job.status === "WITHDRAWN") addAction("恢复展出", "restore", () => jobAction(job.id, "restore", {}));
    if (job.phase === "UPLOADING" && job.error) addAction("恢复暂存上传", "retry-upload", () => jobAction(job.id, "retry-upload", {}));
    if (actions.childElementCount) card.append(actions);
    fragment.append(card);
  }
  $("job-list").replaceChildren(fragment);
}

function openWithdraw(id) {
  state.withdrawID = id;
  $("withdraw-reason").value = "";
  $("withdraw-dialog").showModal();
  $("withdraw-reason").focus();
}

async function jobAction(id, action, body) {
  if (!state.token || state.jobActions.has(id)) return;
  state.jobActions.add(id);
  renderJobs(state.admin?.jobs || []);
  try {
    await api(`/api/admin/jobs/${encodeURIComponent(id)}/${action}`, { admin: true, method: "POST", body });
    state.galleryVersion += 1;
    if (action === "withdraw") removeArtwork(id);
    announce({ withdraw: "作品已撤展。", restore: "作品已恢复展出。", "retry-upload": "暂存图片上传已恢复，任务继续自动处理。" }[action]);
    await Promise.allSettled([refreshAdmin(), refreshGallery()]);
  } catch (error) {
    announce(errorText(error), "error");
  } finally {
    state.jobActions.delete(id);
    renderJobs(state.admin?.jobs || []);
  }
}

function disposeArtwork(controller) {
  controller.disposed = true;
  controller.linkVersion += 1;
  controller.posterVersion += 1;
  controller.linkAbort?.abort();
  controller.posterAbort?.abort();
  clearTimeout(controller.refreshTimer);
  clearTimeout(controller.recoveryTimer);
  clearTimeout(controller.imageTimer);
  clearTimeout(controller.posterPollTimer);
  clearTimeout(controller.posterLinkTimer);
  controller.image?.removeAttribute("src");
  if (controller.loadingImage) {
    controller.loadingImage.onload = null;
    controller.loadingImage.onerror = null;
    controller.loadingImage.removeAttribute("src");
  }
  controller.download.removeAttribute("href");
  controller.posterReady.removeAttribute("href");
  controller.node.remove();
}

function removeArtwork(id) {
  const controller = state.artworks.get(id);
  if (controller) disposeArtwork(controller);
  state.artworks.delete(id);
  renderGalleryCount();
}

function clearArtworks() {
  for (const controller of state.artworks.values()) disposeArtwork(controller);
  state.artworks.clear();
  renderGalleryCount();
}

function renderGalleryCount() {
  $("gallery-count").textContent = String(state.artworks.size);
  $("gallery-empty").hidden = state.artworks.size > 0;
}

async function refreshGallery() {
  if (state.galleryLoading) return;
  state.galleryLoading = true;
  const version = state.galleryVersion;
  $("refresh-gallery-button").disabled = true;
  try {
    const data = await api("/api/artworks");
    if (version !== state.galleryVersion) return;
    const items = (Array.isArray(data.items) ? data.items : []).filter((job) => job.status === "PUBLISHED");
    const ids = new Set(items.map((job) => job.id));
    for (const id of state.artworks.keys()) if (!ids.has(id)) removeArtwork(id);
    for (const job of items) {
      let controller = state.artworks.get(job.id);
      if (!controller) {
        controller = createArtwork(job);
        state.artworks.set(job.id, controller);
        $("artwork-grid").append(controller.node);
        void refreshLinks(controller, "initial");
      } else {
        controller.job = job;
        controller.prompt.textContent = job.prompt;
        controller.prompt.title = job.prompt;
      }
    }
    renderGalleryCount();
    message($("gallery-message"), "");
    $("gallery-updated").textContent = `最近同步 ${clockText(Date.now())} · 画廊每 8 秒同步 · 签名链接到期前自动刷新`;
  } catch (error) {
    if (version !== state.galleryVersion) return;
    // 公共可见性无法确认时清空画面，恢复连接后重新读取授权列表。
    clearArtworks();
    message($("gallery-message"), `画廊同步失败 · ${errorText(error)} 下一轮自动重试。`, "error");
  } finally {
    state.galleryLoading = false;
    $("refresh-gallery-button").disabled = false;
  }
}

function createArtwork(job) {
  const node = element("article", "artwork-card");
  node.dataset.artworkId = job.id;
  node.dataset.testid = "artwork-card";
  const preview = element("div", "artwork-preview");
  preview.append(element("span", "preview-placeholder", "正在请求短时签名链接…"));
  const body = element("div", "artwork-body");
  const heading = element("div", "artwork-heading");
  heading.append(element("p", "artwork-id", job.id), badge(job.source === "FALLBACK" ? "灵感盲盒" : "AI 创作", "success"));
  const prompt = element("p", "artwork-prompt", job.prompt);
  prompt.title = job.prompt;
  const info = element("dl", "delivery-info");
  const fields = {};
  for (const [key, label, initial] of [["domain", "对象域名", "等待链接"], ["expiry", "expiresAt", "等待签发"], ["display", "普通展示", "等待图像加载"], ["download", "原图下载", "私有桶链接直达浏览器"], ["poster", "国内海报", "点击制作后由国内节点合成"]]) {
    const row = element("div");
    fields[key] = element("dd", "", initial);
    if (key === "display") fields[key].dataset.testid = "image-status";
    if (key === "download" || key === "poster") fields[key].dataset.testid = `${key}-status`;
    row.append(element("dt", "", label), fields[key]);
    info.append(row);
  }
  const actions = element("div", "artwork-actions");
  const download = element("a", "button button-secondary", "打开原图下载 ↓");
  configureObjectAnchor(download);
  download.dataset.testid = "download-original";
  const poster = element("button", "button button-secondary", "制作国内海报 ↗");
  poster.type = "button";
  poster.dataset.testid = "generate-poster";
  download.setAttribute("aria-disabled", "true");
  const posterReady = element("a", "button button-secondary poster-ready-link", "打开海报下载 ↗");
  configureObjectAnchor(posterReady);
  posterReady.dataset.testid = "poster-ready-link";
  posterReady.hidden = true;
  actions.append(download, poster);
  const refresh = element("button", "refresh-links-button", "刷新签名链接 ↻");
  refresh.type = "button";
  refresh.dataset.testid = "refresh-links";
  body.append(heading, prompt, info, actions, posterReady, refresh);
  node.append(preview, body);
  const controller = {
    job, node, preview, prompt, fields, download, poster, posterReady, refresh,
    image: null,
    loadingImage: null,
    links: null,
    linkVersion: 0,
    linkAbort: null,
    loading: false,
    disposed: false,
    recoveryAttempts: 0,
    refreshTimer: null,
    recoveryTimer: null,
    imageTimer: null,
    downloadBusy: false,
    posterBusy: false,
    posterRequested: false,
    posterStatus: "IDLE",
    posterVersion: 0,
    posterAbort: null,
    posterPollTimer: null,
    posterLinkTimer: null,
    posterLink: null,
  };
  fields.poster.dataset.status = "IDLE";
  refresh.addEventListener("click", () => void refreshLinks(controller, "manual"));
  download.addEventListener("click", (event) => void openOriginal(event, controller));
  poster.addEventListener("click", () => void requestPoster(controller, "POST"));
  posterReady.addEventListener("click", (event) => void openPoster(event, controller));
  renderArtworkButtons(controller);
  return controller;
}

function objectURL(value) {
  if (typeof value !== "string") throw new Error("对象链接格式无效。 ");
  const url = new URL(value);
  if (url.protocol !== "http:" && url.protocol !== "https:") throw new Error("对象链接协议无效。 ");
  return url.href;
}

function configureObjectAnchor(anchor) {
  anchor.target = "_blank";
  anchor.rel = "noopener noreferrer";
  anchor.referrerPolicy = "no-referrer";
}

function setDisplay(controller, text, tone) {
  controller.fields.display.textContent = text;
  controller.fields.display.dataset.tone = tone;
}

function renderArtworkButtons(controller) {
  const originalReady = !controller.disposed && !controller.downloadBusy && Boolean(controller.links);
  controller.download.setAttribute("aria-disabled", String(!originalReady));
  if (originalReady) controller.download.href = controller.links.urls.original;
  else controller.download.removeAttribute("href");
  const posterPending = ["QUEUED", "RENDERING", "UPLOADING"].includes(controller.posterStatus);
  controller.poster.disabled = controller.disposed || controller.posterBusy || posterPending;
  if (controller.posterBusy) controller.poster.textContent = "正在查询海报…";
  else if (posterPending) controller.poster.textContent = "国内海报处理中…";
  else if (controller.posterLink) controller.poster.textContent = "刷新海报链接 ↻";
  else controller.poster.textContent = controller.posterRequested ? "继续查询海报 ↻" : "制作国内海报 ↗";
  controller.refresh.disabled = controller.loading;
}

// 连续失败最多自动恢复两次，成功加载或手动刷新后重新开始计数。
function recoverArtwork(controller, explanation) {
  if (controller.disposed) return;
  clearTimeout(controller.refreshTimer);
  clearTimeout(controller.imageTimer);
  controller.loading = false;
  if (controller.recoveryAttempts < 2) {
    controller.recoveryAttempts += 1;
    setDisplay(controller, `${explanation} · 自动恢复 ${controller.recoveryAttempts}/2`, "error");
    clearTimeout(controller.recoveryTimer);
    controller.recoveryTimer = setTimeout(() => void refreshLinks(controller, "recovery"), controller.recoveryAttempts * 1500);
  } else {
    setDisplay(controller, `${explanation} · 自动恢复已暂停，请手动刷新链接。`, "error");
  }
  renderArtworkButtons(controller);
}

async function refreshLinks(controller, reason) {
  if (controller.disposed || controller.loading) return controller.links;
  if (reason === "manual") controller.recoveryAttempts = 0;
  controller.loading = true;
  controller.linkVersion += 1;
  const version = controller.linkVersion;
  controller.linkAbort?.abort();
  controller.linkAbort = new AbortController();
  clearTimeout(controller.refreshTimer);
  clearTimeout(controller.recoveryTimer);
  clearTimeout(controller.imageTimer);
  renderArtworkButtons(controller);
  try {
    const result = await api(`/api/artworks/${encodeURIComponent(controller.job.id)}/links`, { signal: controller.linkAbort.signal });
    if (controller.disposed || version !== controller.linkVersion) return null;
    const expires = new Date(result.expiresAt).getTime();
    if (!Number.isFinite(expires) || expires - Date.now() < 5000) throw new Error("链接有效期过短，请检查节点时钟。 ");
    if (!result.urls?.original || !result.urls?.display) throw new Error("签名响应缺少原图或展示图链接。 ");
    controller.links = { expiresAt: result.expiresAt, expires, urls: { original: objectURL(result.urls.original), display: objectURL(result.urls.display), thumbnail: result.urls.thumbnail ? objectURL(result.urls.thumbnail) : null } };
    const domains = [...new Set(Object.values(controller.links.urls).filter(Boolean).map((url) => new URL(url).host))];
    controller.fields.domain.textContent = domains.join(" / ");
    controller.fields.expiry.textContent = new Date(expires).toLocaleString("zh-CN", { hour12: false });
    controller.fields.expiry.title = result.expiresAt;
    controller.fields.expiry.dataset.expiresAt = result.expiresAt;
    setDisplay(controller, "正在从私有桶加载普通图像…", "pending");
    // 普通图片元素直接显示签名资源，展示成功只代表图片可访问。
    const image = new Image();
    controller.loadingImage = image;
    image.referrerPolicy = "no-referrer";
    image.alt = controller.job.prompt || "已发布作品";
    image.decoding = "async";
    const imageFailed = (explanation) => {
      if (controller.disposed || version !== controller.linkVersion) return;
      image.onload = null;
      image.onerror = null;
      recoverArtwork(controller, explanation);
    };
    image.onload = () => {
      if (controller.disposed || version !== controller.linkVersion) return;
      clearTimeout(controller.imageTimer);
      controller.image = image;
      controller.preview.replaceChildren(image);
      controller.recoveryAttempts = 0;
      controller.loading = false;
      setDisplay(controller, "普通图片已显示 · 私有桶直连", "success");
      const ttl = expires - Date.now();
      controller.refreshTimer = setTimeout(() => void refreshLinks(controller, "expiry"), Math.max(1000, ttl - Math.min(30000, ttl / 5)));
      renderArtworkButtons(controller);
    };
    image.onerror = () => imageFailed("对象图像加载失败，请检查签名或网络");
    controller.imageTimer = setTimeout(() => imageFailed("对象图像加载超时"), 15000);
    image.src = controller.links.urls.display;
    renderArtworkButtons(controller);
    return controller.links;
  } catch (error) {
    if (controller.disposed || version !== controller.linkVersion) return null;
    if (error.status === 403 || error.status === 404) {
      removeArtwork(controller.job.id);
      return null;
    }
    controller.links = null;
    recoverArtwork(controller, `签名链接获取失败 · ${errorText(error)}`);
    return null;
  }
}

// 链接有效时沿用真实 a 元素导航，浏览器自行处理对象响应与保存方式。
async function openOriginal(event, controller) {
  if (controller.disposed || controller.downloadBusy || !controller.links) {
    event.preventDefault();
    return;
  }
  if (controller.links.expires - Date.now() >= 5000) {
    controller.fields.download.textContent = "已打开原图链接，请在存储页面保存。";
    controller.fields.download.dataset.tone = "success";
    return;
  }
  event.preventDefault();
  controller.downloadBusy = true;
  renderArtworkButtons(controller);
  controller.fields.download.textContent = "原图链接已到期，正在刷新授权…";
  controller.fields.download.dataset.tone = "pending";
  try {
    const links = await refreshLinks(controller, "manual");
    if (controller.disposed) return;
    if (!links || links.expires - Date.now() < 1000) throw new Error("授权暂不可用，请手动刷新链接后重试。");
    controller.fields.download.textContent = "原图链接已刷新，请再次点击打开原图下载。";
    controller.fields.download.dataset.tone = "success";
  } catch (error) {
    if (controller.disposed) return;
    controller.fields.download.textContent = `原图授权失败 · ${errorText(error)}`;
    controller.fields.download.dataset.tone = "error";
  } finally {
    controller.downloadBusy = false;
    renderArtworkButtons(controller);
  }
}

function setPosterStatus(controller, status, text, tone) {
  controller.posterStatus = status;
  controller.fields.poster.dataset.status = status;
  controller.fields.poster.textContent = text;
  controller.fields.poster.dataset.tone = tone;
}

function clearPosterLink(controller) {
  clearTimeout(controller.posterLinkTimer);
  controller.posterLink = null;
  controller.posterReady.hidden = true;
  controller.posterReady.removeAttribute("href");
}

async function requestPoster(controller, method) {
  if (controller.posterBusy || controller.disposed) return;
  clearTimeout(controller.posterPollTimer);
  clearTimeout(controller.posterLinkTimer);
  controller.posterVersion += 1;
  const version = controller.posterVersion;
  controller.posterAbort?.abort();
  controller.posterAbort = new AbortController();
  controller.posterBusy = true;
  controller.posterRequested = true;
  clearPosterLink(controller);
  renderArtworkButtons(controller);
  setPosterStatus(controller, controller.posterStatus, method === "POST" ? "正在确认本次海报任务…" : "正在查询国内海报状态…", "pending");
  try {
    const result = await api(`/api/artworks/${encodeURIComponent(controller.job.id)}/poster`, { method, body: method === "POST" ? {} : undefined, signal: controller.posterAbort.signal });
    if (controller.disposed || version !== controller.posterVersion) return;
    if (result.status === "READY") {
      const expires = new Date(result.expiresAt).getTime();
      if (!Number.isFinite(expires) || expires - Date.now() < 5000) throw new Error("海报链接有效期过短，请检查节点时钟。");
      controller.posterLink = { url: objectURL(result.url), expires };
      controller.posterReady.href = controller.posterLink.url;
      controller.posterReady.hidden = false;
      controller.posterReady.dataset.expiresAt = result.expiresAt;
      setPosterStatus(controller, "READY", "国内合成已就绪 · 点击下方链接打开私有桶海报。", "success");
      const ttl = expires - Date.now();
      controller.posterLinkTimer = setTimeout(() => void requestPoster(controller, "GET"), Math.max(1000, ttl - Math.min(30000, ttl / 5)));
    } else if (["QUEUED", "RENDERING", "UPLOADING"].includes(result.status)) {
      const labels = { QUEUED: "海报排队中", RENDERING: "国内节点正在合成海报", UPLOADING: "国内节点正在上传海报到私有桶" };
      setPosterStatus(controller, result.status, `${labels[result.status]} · 自动查询本次任务。`, "pending");
      controller.posterPollTimer = setTimeout(() => void requestPoster(controller, "GET"), 1500);
    } else if (result.status === "ERROR") {
      setPosterStatus(controller, "ERROR", result.error ? `${result.error.code} · ${result.error.message}` : "国内海报处理异常，请联系管理员检查。", "error");
    } else {
      throw new Error("节点返回了未知的海报状态。");
    }
  } catch (error) {
    if (controller.disposed || version !== controller.posterVersion) return;
    if (error.status === 403 || (error.status === 404 && error.code !== "POSTER_NOT_FOUND")) {
      removeArtwork(controller.job.id);
      return;
    }
    // 网络异常仅暂停查询，由用户继续确认同一海报；原作品生成接口保持独立。
    setPosterStatus(controller, "ERROR", `${errorText(error)} 点击继续查询本次海报。`, "error");
  } finally {
    if (!controller.disposed && version === controller.posterVersion) {
      controller.posterBusy = false;
      renderArtworkButtons(controller);
    }
  }
}

// 海报就绪后保留手动下载入口，异步查询完成时无需打开弹窗。
async function openPoster(event, controller) {
  if (controller.disposed || !controller.posterLink) {
    event.preventDefault();
    return;
  }
  if (controller.posterLink.expires - Date.now() < 5000) {
    event.preventDefault();
    await requestPoster(controller, "GET");
    if (!controller.disposed && controller.posterLink) {
      setPosterStatus(controller, "READY", "海报链接已刷新，请再次点击打开海报下载。", "success");
    }
    return;
  }
  setPosterStatus(controller, "READY", "已打开海报链接，请在存储页面保存。", "success");
}

async function checkHealth() {
  try {
    const result = await api("/api/health/ready");
    $("health-badge").textContent = result.ok ? "主节点就绪" : "主节点待恢复";
    $("health-badge").className = result.ok ? "badge badge-success" : "badge badge-warning";
  } catch {
    $("health-badge").textContent = "主节点连接中断";
    $("health-badge").className = "badge badge-error";
  }
}

$("connect-form").addEventListener("submit", connect);
$("disconnect-button").addEventListener("click", () => { disconnect(); announce("管理连接已断开，内存 Token 已清空。 "); });
$("generate-form").addEventListener("submit", submitGeneration);
$("prompt").addEventListener("input", updatePromptCount);
$("style-prompt").addEventListener("input", updatePromptCount);
$("retry-submit-button").addEventListener("click", () => void submitGeneration());
$("quota-limit").addEventListener("input", () => { state.quotaDirty = true; });
$("quota-form").addEventListener("submit", (event) => { event.preventDefault(); void changeQuota(false); });
$("reset-quota-button").addEventListener("click", () => void changeQuota(true));
$("show-gallery-button").addEventListener("click", () => void changeVisibility(true));
$("hide-gallery-button").addEventListener("click", () => void changeVisibility(false));
$("refresh-admin-button").addEventListener("click", () => void refreshAdmin());
$("refresh-gallery-button").addEventListener("click", () => void refreshGallery());
$("cancel-withdraw-button").addEventListener("click", () => $("withdraw-dialog").close());
$("withdraw-form").addEventListener("submit", (event) => {
  event.preventDefault();
  const reason = $("withdraw-reason").value.trim();
  if (!reason || !state.withdrawID) return;
  const id = state.withdrawID;
  $("withdraw-dialog").close();
  state.withdrawID = null;
  void jobAction(id, "withdraw", { reason });
});
window.addEventListener("online", () => { void refreshGallery(); void refreshAdmin(); void checkHealth(); });
window.addEventListener("pagehide", () => {
  state.token = "";
  $("admin-token").value = "";
  for (const controller of state.artworks.values()) disposeArtwork(controller);
});
window.addEventListener("pageshow", (event) => { if (event.persisted) location.reload(); });
document.addEventListener("visibilitychange", () => {
  if (document.hidden) return;
  void refreshGallery();
  void refreshAdmin();
  for (const controller of state.artworks.values()) {
    if (controller.links?.expires - Date.now() < 30000 && controller.recoveryAttempts < 2) void refreshLinks(controller, "expiry");
  }
});

renderConnection();
void checkHealth();
void refreshGallery();
setInterval(() => { if (!document.hidden) void refreshAdmin(); }, 3000);
setInterval(() => { if (!document.hidden) void refreshGallery(); }, 8000);
setInterval(() => { if (!document.hidden) void checkHealth(); }, 15000);

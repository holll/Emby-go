/* Emby-go 管理控制台前端 —— 单文件，无依赖 */
let token = localStorage.getItem('emby_token');
let me = null; // /emby/Users/Me：当前用户 ID 与管理员权限
// D03：新建密钥的原文只在创建后显示一次，刷新/离开页面即丢弃。
let createdAPIKey = null;
const content = document.querySelector('#content');
const titleEl = document.querySelector('#page-title');
const crumbEl = document.querySelector('#page-eyebrow');
const toasts = document.querySelector('#toasts');

const esc = value => String(value ?? '').replace(/[&<>'"]/g, char => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;' }[char]));
const icon = name => {
  const paths = {
    refresh: '<path d="M21 12a9 9 0 1 1-2.6-6.4"/><path d="M21 3v6h-6"/>',
    trash: '<path d="M3 6h18"/><path d="M8 6V4h8v2"/><path d="M19 6l-1 14H6L5 6"/><path d="M10 11v6M14 11v6"/>',
    plus: '<path d="M12 5v14M5 12h14"/>',
    film: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M3 9h18M8 4v5M16 4v5M8 15v5M16 15v5"/>',
    archive: '<path d="M3 4h18v5H3z"/><path d="M5 9v11h14V9"/><path d="M10 13h4"/>',
    library: '<rect x="3" y="5" width="6" height="14" rx="1"/><rect x="11" y="7" width="4" height="12" rx="1"/><path d="m17 6 3.2.8 1.4 9.6-2.6.6"/>',
    alert: '<circle cx="12" cy="12" r="9"/><path d="M12 8v4M12 16h.01"/>',
    search: '<circle cx="11" cy="11" r="7"/><path d="m21 21-4.3-4.3"/>',
    probe: '<path d="M4 12h2.5l2-5.5 3 11 2.5-7 1.5 1.5H20"/>',
    play: '<path d="M8 5v14l11-7z"/>',
    more: '<circle cx="5" cy="12" r="1.6"/><circle cx="12" cy="12" r="1.6"/><circle cx="19" cy="12" r="1.6"/>',
    check: '<path d="m5 13 4 4L19 7"/>',
    'arrow-up': '<path d="M12 19V5"/><path d="m5 12 7-7 7 7"/>',
    'arrow-down': '<path d="M12 5v14"/><path d="m19 12-7 7-7-7"/>',
    image: '<rect x="3" y="3" width="18" height="18" rx="2"/><circle cx="8.5" cy="8.5" r="1.5"/><path d="m21 15-5-5L5 21"/>',
    edit: '<path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z"/>',
    x: '<path d="M18 6 6 18M6 6l12 12"/>'
  };
  return `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${paths[name] || ''}</svg>`;
};

// 刮削写入的 NFO <title> 是「番号 标题」（见 internal/scraper/apply.go），
// 标题本身已含番号时，同行里不要再展示一遍番号。
// 判定与后端 metatube.SameNumber / leadingNumber 同构：取标题开头的番号样片段，
// 大写并去掉 - _ . 空白后比较，因此 ABF018 / abf_018 / ABF-018 视为同一个番号，
// 而 ABF-0182、ABF-018X 这类「番号只是前缀片段」的标题不算已带番号。
const compactNumber = value => String(value ?? '').toUpperCase().replace(/[-_.\s]/g, '');
function titleCarriesNumber(title, number) {
  const lead = String(title ?? '').trim().match(/^[A-Za-z0-9._-]+/);
  const normalized = compactNumber(number);
  return !!normalized && !!lead && compactNumber(lead[0]) === normalized;
}
// numberUnlessInTitle 返回需要单独展示的番号（标题已带则为空串）。
const numberUnlessInTitle = (title, number) => (titleCarriesNumber(title, number) ? '' : number);

function toast(message, type = 'ok') {
  const el = document.createElement('div');
  el.className = `toast ${type}`;
  el.textContent = message;
  el.setAttribute('role', type === 'error' ? 'alert' : 'status');
  const selector = typeof topOverlaySelector === 'function' ? topOverlaySelector() : '';
  const overlay = selector ? document.querySelector(selector) : null;
  const feedback = overlay?.querySelector('.overlay-feedback');
  if (feedback && (type === 'error' || !feedback.classList.contains('is-error'))) {
    feedback.hidden = false;
    feedback.textContent = message;
    feedback.setAttribute('role', type === 'error' ? 'alert' : 'status');
    feedback.classList.toggle('is-error', type === 'error');
  }
  toasts.appendChild(el);
  if (type === 'error') {
    const dismiss = document.createElement('button');
    dismiss.className = 'btn btn-sm'; dismiss.textContent = '关闭提示';
    dismiss.addEventListener('click', () => el.remove()); el.appendChild(dismiss);
    return;
  }
  setTimeout(() => { el.classList.add('out'); setTimeout(() => el.remove(), 260); }, 3200);
}

// debounce 返回防抖包装函数：连续触发时只在停止触发 wait 毫秒后执行一次（用于搜索输入等高频事件）。
function debounce(fn, wait = 400) {
  let timer = null;
  return (...args) => {
    clearTimeout(timer);
    timer = setTimeout(() => { timer = null; fn(...args); }, wait);
  };
}

async function api(path, options = {}, read = response => response.json()) {
  const requestToken = token;
  const currentIdentity = () => localStorage.getItem('emby_token') === requestToken;
  const identityError = () => Object.assign(new Error('登录身份已变更，请重新打开页面'), { status: 401, code: 'IDENTITY_CHANGED' });
  if (!currentIdentity()) throw identityError();
  const headers = { 'X-Emby-Token': requestToken, ...(options.headers || {}) };
  if (!(options.body instanceof FormData) && !headers['Content-Type']) headers['Content-Type'] = 'application/json';
  const response = await fetch('/api/admin' + path, { ...options, headers });
  if (!currentIdentity()) throw identityError();
  if (response.status === 401) {
    localStorage.removeItem('emby_token');
    window.location.replace('/');
    const error = new Error('登录已失效');
    error.status = 401;
    throw error;
  }
  if (!response.ok) {
    let message = '请求失败';
    let code;
    try { const body = await response.json(); message = body.error || message; code = body.code; } catch { /* ignore */ }
    if (!currentIdentity()) throw identityError();
    const error = new Error(message);
    error.status = response.status;
    error.code = code;
    throw error;
  }
  const webhookStatus = response.headers?.get?.('X-Webhook-Status');
  if (webhookStatus === 'partial') toast('部分通知未送达，业务操作已完成。', 'error');
  if (response.status === 204) {
    return webhookStatus ? { webhook_status: webhookStatus } : null;
  }
  const result = await read(response);
  if (!currentIdentity()) throw identityError();
  return result;
}

async function deleteIndexedItem(id) {
  const result = await api('/items/' + id, { method: 'DELETE' });
  if (result?.webhook_status === 'failed') {
    toast('索引已删除，但删除联动通知失败；请人工核对远端，不要重复删除。', 'error');
  } else if (result?.webhook_status === 'partial') {
    // api() 已统一提示“部分通知未送达，业务操作已完成”，这里不重复。
  } else if (result?.webhook_status === 'skipped') {
    toast('索引已删除，但源路径不符合通知条件，未发送删除联动。', 'error');
  } else if (result?.webhook_status === 'sent') {
    toast('索引已删除；接收端已确认通知，请以接收端日志核对远端结果。', 'ok');
  } else {
    toast('已删除索引', 'ok');
  }
}

const STATUS_TEXT = {
  success: '已刮削',
  manual: '手动录入',
  pending: '未刮削',
  needs_attention: '需处理',
  failed: '失败',
  skipped: '跳过'
};
const statusBadge = status => {
  const key = Object.prototype.hasOwnProperty.call(STATUS_TEXT, status) ? status : 'manual';
  return `<span class="badge ${esc(key)}">${esc(STATUS_TEXT[key] || status)}</span>`;
};
const protoBadge = proto => proto ? `<span class="protocol ${esc(String(proto).toLowerCase())}">${esc(proto)}</span>` : '<span class="protocol">—</span>';

function empty(title, desc) {
  return `<div class="empty">${icon('archive')}<p>${esc(title)}</p><small>${esc(desc || '')}</small></div>`;
}

function skeletonPanel(lines = 4) {
  return `<div class="panel"><div class="skeleton" style="height:18px;width:36%;margin-bottom:16px"></div>
    ${Array.from({ length: lines }, () => `<div class="skeleton" style="height:30px;margin-top:10px"></div>`).join('')}</div>`;
}

const META = {
  overview: { title: '总览', crumb: 'Archive / Overview' },
  libraries: { title: '媒体库', crumb: 'Archive / Libraries' },
  items: { title: '媒体墙', crumb: 'Archive / Wall' },
  settings: { title: '设置', crumb: 'Archive / Settings' },
  firewall: { title: '防火墙', crumb: 'Archive / Firewall' },
  logs: { title: '运行日志', crumb: 'Archive / Logs' },
  scheduled: { title: '计划任务', crumb: 'Archive / Scheduled' },
  tasks: { title: '任务中心', crumb: 'Archive / Tasks' },
  scrape: { title: '媒体入库', crumb: 'Archive / Intake' },
  translate: { title: '独立翻译', crumb: 'Archive / Translate' }
};

function setMeta(name) {
  const meta = META[name] || { title: '管理后台', crumb: 'Archive' };
  titleEl.textContent = meta.title;
  crumbEl.textContent = meta.crumb;
  document.querySelectorAll('.nav-item').forEach(btn => {
    btn.classList.toggle('is-active', btn.dataset.page === name);
    if (btn.dataset.page === name) btn.setAttribute('aria-current', 'page');
    else btn.removeAttribute('aria-current');
  });
}

// 异步保存只刷新提交所属的导航，不能把用户拉回已经离开的页面。
function refreshPage(render, gen) {
  if (gen !== pageGen) return;
  return render();
}

/* ---------------------------------------------------------------- 总览 */
let dashboardStop = null;
let overviewCardsStop = null;
function stopDashboardPolling() {
  if (typeof dashboardStop === 'function') dashboardStop();
  dashboardStop = null;
  overviewCardsStop?.();
  overviewCardsStop = null;
}

// 正在播放会话卡：数据来自 Emby 的 GET /Sessions（本项目只记录播放会话），
// 与 Emby 控制台一致地展示「谁在播哪部、播到哪」。
function sessionsPanel(sessions) {
  if (!sessions.length) return '<p class="dash-note">当前没有正在播放的会话。</p>';
  return `<ul class="dash-session-list">${sessions.map(session => {
    const item = session.NowPlayingItem || {};
    const title = item.Name || '未知条目';
    const total = Number(item.RunTimeTicks) || 0;
    const position = Number(session.PlayState?.PositionTicks) || 0;
    const percent = total > 0 ? Math.min(100, Math.round(position / total * 100)) : 0;
    const poster = item.ImageTags?.Primary ? embyImageURL(item, 'Primary', 80) : '';
    const detail = [session.UserName || '未知用户', total ? `${percent}%` : '', position ? ticksToClock(position) : ''].filter(Boolean).join(' · ');
    return `<li><button type="button" class="dash-session" data-session-item="${esc(item.Id || '')}">
      ${smallPoster(poster)}
      <span class="dash-session-body"><strong>${esc(title)}</strong><small>${esc(detail)}</small>${total ? `<span class="dash-session-progress"><i style="width:${percent}%"></i></span>` : ''}</span>
    </button></li>`;
  }).join('')}</ul>`;
}

// 概览「运行中的任务」：数据来自 /tasks 的实时并集（同一 id 以内存状态为准）。
// 首页保持只读（web_dashboard_test 明确禁止 pageOverview 出现写请求），停止入口留在
// 计划任务页与任务中心，这里只给「查看」。
function tasksPanel(tasks) {
  if (!tasks.length) return '<p class="dash-note">当前没有运行中的任务。</p>';
  return `<ul class="dash-task-list">${tasks.map(item => {
    const label = TASK_TYPE_TEXT[item.type] || item.type || '未知任务';
    return `<li class="dash-task" data-task-id="${esc(item.id)}">
      <span class="dash-task-body"><strong>${esc(label)}</strong><small>${esc(scheduledElapsed(item.started_at) || '刚启动')}</small></span>
      <span class="dash-task-actions"><button type="button" class="btn btn-sm" data-task-open>查看</button></span>
    </li>`;
  }).join('')}</ul>`;
}

// 概览「最近活动」：播放记录摘要（同用户同影片合并），完整列表在防火墙页。
// 时间为 UTC 原文截断显示——不偷偷做本地时区换算，避免和后台日志对不上。
function activityTime(value, withSeconds = false) {
  const text = String(value || '');
  return /^\d{4}-\d{2}-\d{2}T/.test(text) ? text.replace('T', ' ').slice(0, withSeconds ? 19 : 16) + ' UTC' : text;
}

function playbackPoster(event) {
  return smallPoster(event.has_poster ? `/emby/Items/${encodeURIComponent(event.movie_id)}/Images/Primary?maxWidth=80` : '');
}

function smallPoster(src) {
  return `<span class="playback-poster" aria-hidden="true">${icon('film')}${src ? `<img src="${esc(src)}" width="40" height="60" loading="lazy" decoding="async" alt="">` : ''}</span>`;
}

// Capture image errors (they do not bubble) and reveal the placeholder beneath.
content.addEventListener('error', event => {
  if (event.target.matches('.playback-poster > img')) event.target.remove();
}, true);

function activityPanel(events) {
  if (!events.length) return '<p class="dash-note">最近还没有播放记录。</p>';
  return `<ul class="dash-activity-list">${events.map(event => {
    const title = event.movie_title || (event.movie_id ? '#' + event.movie_id : '未知条目');
    const user = event.user_name || '已删除用户';
    const count = event.play_count > 0 ? ` · ${event.play_count} 次` : '';
    const position = ticksToClock(event.position_ticks);
    return `<li class="dash-activity">${playbackPoster(event)}
      <div class="dash-activity-body">
        <strong>${esc(title)}</strong><small>${esc(user + count)}</small>
        <span class="dash-activity-event">${esc(playbackKindText(event.last_kind))}${position === '—' ? '' : ` · ${position}`}</span>
        <time datetime="${esc(event.last_at)}">${esc(activityTime(event.last_at))}</time>
      </div></li>`;
  }).join('')}</ul>`;
}

async function pageOverview() {
  const gen = pageGen, identity = token;
  stopDashboardPolling();
  if (typeof mountDashboard !== 'function') {
    content.innerHTML = '<section class="panel" role="alert"><h2>监控资源未加载</h2><p>请刷新页面重试；没有读取到的指标不会显示为零。</p></section>';
    return;
  }
  const current = () => gen === pageGen && token === identity && localStorage.getItem('emby_token') === identity;
  dashboardStop = mountDashboard(content, { apiRequest: api, isCurrent: current });
  const libraryRefresh = content.querySelector('#overview-library-refresh');
  const libraryList = content.querySelector('#overview-library-list');
  const scanNote = content.querySelector('#overview-scan');
  const serviceRefresh = content.querySelector('#service-status-refresh');
  const serviceCards = content.querySelector('#overview-service-cards');
  const serviceNote = content.querySelector('#service-status-note');
  const sessionsBox = content.querySelector('#overview-sessions');
  const sessionsCount = content.querySelector('[data-dash="sessions-count"]');
  const tasksBox = content.querySelector('#overview-tasks');
  const tasksCount = content.querySelector('[data-dash="tasks-count"]');
  const activityBox = content.querySelector('#overview-activity');
  const activityDisclosure = content.querySelector('#overview-activity-disclosure');
  const activityMore = content.querySelector('#overview-activity-more');
  let sessions = [], runningTasks = [];
  const refresh = async (button, read) => {
    if (!current() || button.getAttribute('aria-disabled') === 'true') return;
    button.setAttribute('aria-disabled', 'true');
    try { await read(); }
    finally { button.removeAttribute('aria-disabled'); }
  };
  const readLibraries = () => refresh(libraryRefresh, async () => {
    scanNote.textContent = '正在读取扫描快照…';
    const [libraries, scan] = await Promise.allSettled([api('/libraries'), api('/scan/progress')]);
    if (!current()) return;
    if (libraries.status === 'fulfilled' && Array.isArray(libraries.value.items)) {
      const { items, total = items.length } = libraries.value;
      const rows = list => `<ul class="dash-library-list">${list.map(lib => `<li><span>${esc(lib.Name)}</span><strong>${esc(lib.count ?? '—')} 部</strong></li>`).join('')}</ul>`;
      libraryList.innerHTML = `<p class="dash-note">共 ${esc(total)} 个媒体库</p>${items.length ? rows(items) : '<p>尚未添加媒体库</p>'}`;
    } else libraryList.textContent = '媒体库列表暂不可用。';
    if (scan.status !== 'fulfilled' || typeof scan.value?.running !== 'boolean') {
      scanNote.textContent = '扫描状态暂不可用';
    } else if (scan.value.running) {
      const { library_name, total, done } = scan.value;
      scanNote.textContent = `扫描快照：${library_name || '正在准备扫描'}${total > 0 ? ` · ${done} / ${total}` : ''}`;
    } else scanNote.textContent = '扫描快照：当前无扫描';
  });
  const readService = () => refresh(serviceRefresh, () => renderServiceStatus(serviceCards, serviceNote, current));
  const readSessions = async () => {
    if (!current()) return;
    try {
      const list = await embyRequest('/Sessions');
      if (!current() || !Array.isArray(list)) return;
      sessions = list;
      sessionsBox.innerHTML = sessionsPanel(list);
      if (sessionsCount) sessionsCount.textContent = `${list.length} 个会话`;
    } catch (error) {
      if (!current()) return;
      sessionsBox.innerHTML = `<p class="dash-note" role="status">播放会话读取失败：${esc(error.message || '请求失败')}</p>`;
      if (sessionsCount) sessionsCount.textContent = '—';
    }
  };
  sessionsBox.addEventListener('click', event => {
    const button = event.target.closest('[data-session-item]');
    if (!button || !current()) return;
    const session = sessions.find(entry => String(entry.NowPlayingItem?.Id) === button.dataset.sessionItem);
    if (session?.NowPlayingItem) openDetail(session.NowPlayingItem);
  });
  const readTasks = async () => {
    if (!current()) return;
    try {
      const data = await api('/tasks');
      if (!current()) return;
      const items = Array.isArray(data.items) ? data.items : [];
      runningTasks = items.filter(item => item.status === 'running' || item.status === 'queued');
      tasksBox.innerHTML = tasksPanel(runningTasks);
      if (tasksCount) tasksCount.textContent = runningTasks.length ? `${runningTasks.length} 个进行中` : '空闲';
    } catch (error) {
      if (!current()) return;
      tasksBox.innerHTML = `<p class="dash-note" role="status">运行任务读取失败：${esc(error.message || '请求失败')}</p>`;
      if (tasksCount) tasksCount.textContent = '—';
    }
  };
  tasksBox.addEventListener('click', event => {
    if (!current() || !event.target.closest('[data-task-open]')) return;
    navigatePage('tasks');
  });
  const readActivity = async () => {
    if (!current()) return;
    try {
      const data = await api('/playback-events?limit=7');
      if (!current()) return;
      const items = Array.isArray(data.items) ? data.items : [];
      const preview = activityPanel(items.slice(0, 3));
      const more = items.length > 3 ? activityPanel(items.slice(3)) : '';
      if (activityBox.innerHTML !== preview) activityBox.innerHTML = preview;
      if (activityMore.innerHTML !== more) activityMore.innerHTML = more;
      activityDisclosure.hidden = !more;
    } catch (error) {
      if (!current()) return;
      activityBox.innerHTML = `<p class="dash-note" role="status">最近活动读取失败：${esc(error.message || '请求失败')}</p>`;
      activityDisclosure.hidden = true;
    }
  };
  libraryRefresh.addEventListener('click', readLibraries);
  serviceRefresh.addEventListener('click', readService);
  // 后台标签不发起新一轮请求，恢复可见立即刷新；上一轮未完成时不叠加。
  let timer, refreshing = false, disposed = false;
  const refreshCards = async () => {
    if (disposed || !current() || document.hidden || refreshing) return;
    refreshing = true;
    try { await Promise.all([readSessions(), readTasks(), readActivity()]); }
    finally {
      refreshing = false;
      if (!disposed && current() && !document.hidden) timer = setTimeout(refreshCards, 10000);
    }
  };
  const onVisibility = () => {
    clearTimeout(timer);
    if (!document.hidden) void refreshCards();
  };
  document.addEventListener('visibilitychange', onVisibility);
  overviewCardsStop = () => {
    disposed = true;
    clearTimeout(timer);
    document.removeEventListener('visibilitychange', onVisibility);
  };
  await Promise.all([readLibraries(), readService(), refreshCards()]);
}

/* ---------------------------------------------------------------- 媒体库 */
let librarySpritesStop = null, libraryPageGen = 0;
function stopLibrarySprites() { librarySpritesStop?.(); librarySpritesStop = null; }
async function pageLibraries() {
  const gen = pageGen, identity = token, requestGen = ++libraryPageGen;
  stopLibrarySprites();
  stopSecurity();
  const current = () => gen === pageGen && requestGen === libraryPageGen && token === identity && localStorage.getItem('emby_token') === identity;
  const data = await api('/libraries');
  if (!current()) return; // 导航、重读或身份变化后，不接入迟到结果。
  const host = content;
  const expanded = new Set([...host.querySelectorAll('[data-lib-settings][aria-expanded="true"]')].map(button => button.dataset.libSettings));
  const items = data.items || [];
  const total = data.total ?? items.length;
  host.innerHTML = `
    <section class="panel">
      <div class="panel-head library-toolbar">
        <div>
          <h2>媒体库</h2>
          <span class="hint" style="margin:0">共 ${esc(total)} 个 · 顺序即 Emby 客户端里的库顺序</span>
        </div>
        <div class="panel-actions">
          <button type="button" class="btn" data-lib-scan-all${items.length ? '' : ' disabled'}>${icon('refresh')}<span>全部扫描</span></button>
          <a class="btn" href="?new=scan#scheduled">设置定时扫描</a>
          <button type="button" class="btn btn-accent" data-lib-add>${icon('plus')}<span>添加媒体库</span></button>
        </div>
      </div>
      ${items.length ? `<div class="library-grid">${items.map((item, index) => {
        const id = esc(item.Id), open = expanded.has(String(item.Id));
        const paths = Array.isArray(item.Paths) && item.Paths.length ? item.Paths : [item.Path];
        return `<article class="library-card">
        <div class="library-cover">${item.cover
          ? `<img loading="lazy" width="480" height="270" src="${esc(item.cover)}?maxWidth=480${item.cover_tag ? '&amp;tag=' + esc(encodeURIComponent(item.cover_tag)) : ''}" alt="">`
          : `<span class="library-cover-fallback">${icon('film')}</span>`}</div>
        <div class="library-card-body">
          <h3 class="library-title">${esc(item.Name)}</h3>
          <p class="library-meta"><span class="library-count">${esc(item.count ?? 0)} 部影片</span><span class="library-id mono">ID ${id}</span></p>
        </div>
        <div class="library-card-actions">
          <div class="library-actions">
            <button type="button" class="btn btn-sm" data-lib-scan="${id}" title="仅扫描该媒体库">${icon('refresh')}<span>扫描</span></button>
            <button type="button" class="btn btn-sm" data-lib-settings="${id}" aria-label="设置「${esc(item.Name)}」" aria-controls="library-settings-${id}" aria-expanded="${open}"><span>设置</span></button>
          </div>
          <div class="library-card-settings" id="library-settings-${id}"${open ? '' : ' hidden'}>
            ${paths.map(path => `<p class="library-path mono" title="${esc(path)}">${esc(path)}</p>`).join('')}
            ${me?.is_admin ? `<label class="library-auto-scrape"><input type="checkbox" data-auto-scrape="${id}"${item.auto_scrape_new ? ' checked' : ''}> 发现新媒体后自动刮削</label>` : ''}
            <div class="lib-order">
              <button type="button" class="icon-btn" data-lib-move="up" data-lib="${id}" title="上移" aria-label="上移「${esc(item.Name)}」"${index === 0 ? ' disabled' : ''}>${icon('arrow-up')}</button>
              <button type="button" class="icon-btn" data-lib-move="down" data-lib="${id}" title="下移" aria-label="下移「${esc(item.Name)}」"${index === items.length - 1 ? ' disabled' : ''}>${icon('arrow-down')}</button>
            </div>
            <div class="library-actions">
              ${me?.is_admin ? `<button type="button" class="btn btn-sm" data-lib-edit="${id}" title="编辑名称与文件夹">${icon('edit')}<span>编辑</span></button>` : ''}
              <button type="button" class="btn btn-sm" data-lib-cover="${id}" title="上传封面图片">${icon('image')}<span>封面</span></button>
              <button type="button" class="btn btn-sm" data-lib-cover-preview="${id}">封面管理</button>
              ${item.cover ? `<button type="button" class="btn btn-sm" data-lib-cover-clear="${id}" title="移除封面（回退自动封面）">${icon('x')}<span>移除封面</span></button>` : ''}
              ${me?.is_admin ? `<button type="button" class="btn btn-sm library-sprite-open" data-lib-sprites="${id}" aria-haspopup="dialog" aria-controls="library-sprite-settings">预览设置</button>` : ''}
            </div>
            <div class="library-actions library-danger">
              <button type="button" class="btn btn-sm btn-danger" data-lib-delete="${id}" title="删除媒体库索引（不删文件）">${icon('trash')}<span>删除索引</span></button>
            </div>
          </div>
        </div>
      </article>`;
      }).join('')}</div>` : empty('还没有媒体库', '先在下方登记一个存放 .strm 的目录。')}
    </section>
    <dialog id="library-sprite-settings" class="library-sprite-dialog" aria-labelledby="library-sprite-heading"><div class="library-sprite-dialog-head"><h2 id="library-sprite-heading">视频预览设置</h2><button type="button" class="btn" data-library-sprite-close aria-label="关闭视频预览设置">关闭</button></div><div data-library-sprite-body></div></dialog>
    <section class="panel" id="library-add-panel">
      <h2>添加媒体库</h2>
      <form id="library-form" class="field-grid">
        <div class="field"><label for="lib-name">名称</label><input id="lib-name" name="Name" placeholder="如 AV / FC2" required></div>
        <div class="field full"><label>文件夹</label><div id="lib-paths" class="library-path-list"></div>
          <div><button type="button" class="btn btn-sm" id="lib-add-path">${icon('plus')}<span>添加文件夹</span></button></div>
        </div>
        <div class="form-foot" style="grid-column:1/-1"><button class="btn btn-accent">${icon('plus')}<span>添加</span></button></div>
      </form>
    </section>
    <input type="file" id="lib-cover-file" accept="image/*" hidden>`;
  host.querySelector('[data-lib-scan-all]').addEventListener('click', () => runScan());
  host.querySelectorAll('[data-lib-scan]').forEach(button => button.addEventListener('click', () => runScan(button.dataset.libScan)));
  host.querySelectorAll('[data-lib-settings]').forEach(button => button.addEventListener('click', () => {
    const panel = document.getElementById(button.getAttribute('aria-controls'));
    panel.hidden = !panel.hidden;
    button.setAttribute('aria-expanded', String(!panel.hidden));
  }));
  const refresh = () => { if (current()) return refreshPage(pageLibraries, gen); };
  const spriteSettings = host.querySelector('#library-sprite-settings');
  host.querySelectorAll('[data-lib-sprites]').forEach(button => button.addEventListener('click', () => {
    if (!current() || !me?.is_admin) return;
    stopLibrarySprites();
    const library = items.find(item => String(item.Id) === button.dataset.libSprites);
    if (!library) return;
    const spriteBody = spriteSettings.querySelector('[data-library-sprite-body]');
    const close = () => stopLibrarySprites();
    const cancel = event => { event.preventDefault(); close(); };
    const closeButton = spriteSettings.querySelector('[data-library-sprite-close]');
    spriteSettings.addEventListener('cancel', cancel);
    closeButton.addEventListener('click', close);
    const dispose = typeof mountLibrarySprites === 'function' ? mountLibrarySprites(spriteBody, { library, apiRequest: api,
      isCurrent: () => current() && spriteSettings.open && host.querySelector('#library-sprite-settings') === spriteSettings,
      onSaved: value => { if (current()) library.sprite_interval_seconds = value; }
    }) : () => {};
    if (typeof mountLibrarySprites !== 'function') spriteBody.textContent = '视频预览设置资源未加载，请刷新页面重试。';
    librarySpritesStop = () => {
      dispose(); spriteSettings.removeEventListener('cancel', cancel); closeButton.removeEventListener('click', close);
      if (spriteSettings.open) spriteSettings.close();
      spriteBody.innerHTML = '';
      if (button.isConnected && current()) button.focus({ preventScroll: true });
    };
    spriteSettings.showModal();
    closeButton.focus({ preventScroll: true });
  }));
  host.querySelector('[data-lib-add]')?.addEventListener('click', () => {
    const panel = host.querySelector('#library-add-panel');
    panel?.scrollIntoView({ block: 'start', behavior: 'smooth' });
    host.querySelector('#lib-name')?.focus({ preventScroll: true });
  });
  const addFormPaths = host.querySelector('#lib-paths');
  if (addFormPaths) {
    const addPathRow = mountLibraryPathRows(addFormPaths, ['']);
    // 兼容旧的自动化/脚本选择器；提交仍读取全部 data-lib-path 行。
    const firstPath = addFormPaths.querySelector('input');
    if (firstPath) firstPath.id = 'lib-path';
    host.querySelector('#lib-add-path').addEventListener('click', () => addPathRow().querySelector('input')?.focus());
  }
  host.querySelector('#library-form').addEventListener('submit', async event => {
    event.preventDefault();
    const name = event.target.querySelector('#lib-name').value.trim();
    const paths = [...event.target.querySelectorAll('[data-lib-path]')].map(input => input.value.trim()).filter(Boolean);
    if (!name || !paths.length) { toast('请填写名称和至少一个文件夹', 'error'); return; }
    try {
      const lib = await api('/libraries', { method: 'POST', body: JSON.stringify({ Name: name, Paths: paths }) });
      toast(`已添加媒体库「${lib.Name}」`);
      refresh();
    } catch (e) { toast(e.message, 'error'); }
  });
  host.querySelectorAll('[data-auto-scrape]').forEach(input => input.addEventListener('change', async () => {
    const enabled = input.checked;
    input.disabled = true;
    try {
      await api(`/libraries/${encodeURIComponent(input.dataset.autoScrape)}/auto-scrape`, {
        method: 'PUT', body: JSON.stringify({ enabled })
      });
      if (current()) toast(enabled ? '已开启该库新媒体自动刮削' : '已关闭该库新媒体自动刮削');
    } catch (error) {
      input.checked = !enabled;
      if (current()) toast(error.message, 'error');
    } finally {
      input.disabled = false;
    }
  }));
  host.querySelectorAll('[data-lib-move]').forEach(button => button.addEventListener('click', async () => {
    button.disabled = true;
    try {
      await api('/libraries/' + button.dataset.lib + '/move', { method: 'POST', body: JSON.stringify({ direction: button.dataset.libMove }) });
      refresh();
    } catch (e) { toast(e.message, 'error'); button.disabled = false; }
  }));
  // 上传封面：所有「封面」按钮共用同一个隐藏 file input，先记住目标库再打开选择器。
  host.querySelectorAll('[data-lib-edit]').forEach(button => button.addEventListener('click', () => {
    if (!current() || !me?.is_admin) return;
    const library = items.find(item => String(item.Id) === button.dataset.libEdit);
    if (!library) return;
    openLibraryEditDialog({ library, onSaved: refresh });
  }));
  host.querySelectorAll('[data-lib-cover-preview]').forEach(button => button.addEventListener('click', () => {
    const item = items.find(library => String(library.Id) === button.dataset.libCoverPreview);
    void openCoverDialog({ name: item.Name, library: item.Id, refresh });
  }));
  const coverInput = host.querySelector('#lib-cover-file');
  let coverTarget = null;
  host.querySelectorAll('[data-lib-cover]').forEach(button => button.addEventListener('click', () => {
    coverTarget = button.dataset.libCover;
    coverInput.value = '';
    coverInput.click();
  }));
  coverInput.addEventListener('change', async () => {
    const file = coverInput.files && coverInput.files[0];
    if (!file || !coverTarget) return;
    const form = new FormData();
    form.append('file', file);
    try {
      await api('/libraries/' + coverTarget + '/cover', { method: 'POST', body: form });
      toast('封面已更新', 'ok');
      refresh();
    } catch (e) { toast(e.message, 'error'); }
  });
  host.querySelectorAll('[data-lib-cover-clear]').forEach(button => button.addEventListener('click', async () => {
    if (!confirm('移除上传的封面？将回退到目录自带图或影片代表图。')) return;
    try { await api('/libraries/' + button.dataset.libCoverClear + '/cover', { method: 'DELETE' }); toast('封面已移除', 'ok'); refresh(); }
    catch (e) { toast(e.message, 'error'); }
  }));
  host.querySelectorAll('[data-lib-delete]').forEach(button => button.addEventListener('click', async () => {
    if (!confirm('删除该媒体库及其影片索引？不会删除磁盘文件，但该库影片的播放进度/收藏会一并清除。')) return;
    try { await api('/libraries/' + button.dataset.libDelete, { method: 'DELETE' }); toast('媒体库已删除', 'ok'); refresh(); }
    catch (e) { toast(e.message, 'error'); }
  }));
}

// 媒体库可包含多个文件夹：同一编辑器用于新建表单和编辑弹窗。
function mountLibraryPathRows(container, paths) {
  const add = (value = '') => {
    const row = document.createElement('div');
    row.className = 'library-path-row';
    const input = document.createElement('input');
    input.type = 'text'; input.name = 'Paths'; input.value = value;
    input.placeholder = '服务器上的绝对路径'; input.dataset.libPath = '';
    input.setAttribute('aria-label', '文件夹路径');
    const remove = document.createElement('button');
    remove.type = 'button'; remove.className = 'icon-btn';
    remove.title = '移除文件夹'; remove.setAttribute('aria-label', '移除文件夹');
    remove.innerHTML = icon('x');
    remove.addEventListener('click', () => {
      if (container.children.length === 1) input.value = '';
      else row.remove();
    });
    row.append(input, remove);
    container.append(row);
    return row;
  };
  (paths.length ? paths : ['']).forEach(add);
  return add;
}

function openLibraryEditDialog({ library, onSaved }) {
  const dialog = document.createElement('dialog');
  dialog.id = 'library-edit-dialog';
  dialog.className = 'scrape-overlay';
  dialog.setAttribute('aria-labelledby', 'library-edit-title');
  dialog.innerHTML = `<div class="scrape-modal library-edit-modal">
    <header class="scrape-head"><strong id="library-edit-title">编辑媒体库</strong>
      <form method="dialog"><button class="btn btn-sm">关闭</button></form></header>
    <form class="scrape-body" data-library-edit-form>
      <div class="field"><label for="library-edit-name">名称</label><input id="library-edit-name" name="Name" required></div>
      <div class="field"><label>文件夹</label><div data-library-edit-paths class="library-path-list"></div>
        <div><button type="button" class="btn btn-sm" data-library-edit-add>${icon('plus')}<span>添加文件夹</span></button></div>
        <p class="hint" style="margin:0">保存后立即生效。被移除目录里已索引的影片会在下次完整扫描当前文件夹后清理；保存本身不触发扫描。</p>
      </div>
      <p class="hint" role="status" data-library-edit-status style="margin:0"></p>
      <div class="row-actions"><button type="button" class="btn" data-library-edit-cancel>取消</button><button class="btn btn-accent" data-library-edit-save>保存</button></div>
    </form></div>`;
  document.body.append(dialog);
  const form = dialog.querySelector('[data-library-edit-form]');
  const nameInput = dialog.querySelector('#library-edit-name');
  const pathsBox = dialog.querySelector('[data-library-edit-paths]');
  const status = dialog.querySelector('[data-library-edit-status]');
  const save = dialog.querySelector('[data-library-edit-save]');
  const cancel = dialog.querySelector('[data-library-edit-cancel]');
  nameInput.value = library.Name;
  const addPathRow = mountLibraryPathRows(pathsBox, Array.isArray(library.Paths) && library.Paths.length ? library.Paths : [library.Path]);
  dialog.querySelector('[data-library-edit-add]').addEventListener('click', () => addPathRow().querySelector('input')?.focus());
  cancel.addEventListener('click', () => dialog.close());
  dialog.addEventListener('close', () => dialog.remove(), { once: true });
  form.addEventListener('submit', async event => {
    event.preventDefault();
    const name = nameInput.value.trim();
    const paths = [...pathsBox.querySelectorAll('[data-lib-path]')].map(input => input.value.trim()).filter(Boolean);
    if (!name || !paths.length) { status.textContent = '请填写名称和至少一个文件夹。'; return; }
    save.disabled = cancel.disabled = true;
    status.textContent = '正在保存…';
    try {
      await api('/libraries/' + encodeURIComponent(library.Id), { method: 'PUT', body: JSON.stringify({ Name: name, Paths: paths }) });
      toast(`已更新媒体库「${name}」`);
      dialog.close();
      onSaved?.();
    } catch (e) {
      status.textContent = e.message;
      save.disabled = cancel.disabled = false;
    }
  });
  dialog.showModal();
  nameInput.focus();
}

/* ---------------------------------------------------------------- 单项封面 */
async function openCoverDialog({ name, library, collection, refresh }) {
  const base = library ? '/library-cover' : '/collection-cover';
  const target = library ? { library } : { collection };
  const query = new URLSearchParams(target);
  const run = library ? { libraries: [library] } : { collections: [collection] };
  const dialog = document.createElement('dialog');
  dialog.id = 'cover-preview-dialog';
  dialog.className = 'scrape-overlay';
  dialog.setAttribute('aria-labelledby', 'cover-preview-title');
  dialog.innerHTML = `<div class="scrape-modal cover-preview-modal">
    <header class="scrape-head"><strong id="cover-preview-title">封面 · ${esc(name)}</strong>
      <form method="dialog"><button class="btn btn-sm" autofocus>关闭</button></form></header>
    <div class="scrape-body"><p class="hint" data-cover-source></p>
      <p class="hint">预览不会修改当前封面，自定义图不会被覆盖。</p>
      <img data-cover-preview alt="拼贴封面预览" hidden>
      <p role="status" data-cover-status>正在读取封面…</p>
      <div class="row-actions"><button type="button" class="btn btn-accent" data-cover-apply disabled>应用到当前项</button>
      <button type="button" class="btn" data-cover-revert hidden disabled>撤销拼贴</button></div>
    </div></div>`;
  document.body.append(dialog);
  dialog.showModal();
  const controller = new AbortController();
  const image = dialog.querySelector('[data-cover-preview]');
  const sourceLabel = dialog.querySelector('[data-cover-source]');
  const status = dialog.querySelector('[data-cover-status]');
  const apply = dialog.querySelector('[data-cover-apply]');
  const revert = dialog.querySelector('[data-cover-revert]');
  let objectURL, changed = false;
  dialog.addEventListener('close', () => {
    controller.abort();
    if (objectURL) URL.revokeObjectURL(objectURL);
    dialog.remove();
    if (changed) refresh();
  }, { once: true });
  const labels = { upload: '上传图', directory: '目录图', collage: '拼贴', representative: '代表影片图', custom: '自定义图', none: '无封面' };
  const readSource = async () => {
    const info = await api(`${base}/info?${query}`, { signal: controller.signal });
    sourceLabel.textContent = `当前封面：${labels[info.source] || '未知'}`;
    revert.hidden = info.source !== 'collage';
    return info.protected || ['upload', 'directory', 'custom'].includes(info.source);
  };
  let protectedCover = false;
  const mutate = async action => {
    apply.disabled = revert.disabled = true;
    status.textContent = action === 'run' ? '正在生成封面…' : '正在撤销拼贴…';
    try {
      const body = action === 'run' ? { ...run, apply: true } : target;
      const result = await api(`${base}/${action}`, { method: 'POST', body: JSON.stringify(body) });
      changed = true;
      if (!dialog.open) { refresh(); return; }
      if (action === 'run') {
        const task = new URLSearchParams({ task_id: result.task_id, instance_id: result.instance_id });
        let finished = false;
        for (let i = 0; i < 600 && dialog.open; i++) {
          const progress = await api(`${base}/status?${task}`, { signal: controller.signal });
          if (!progress.running) {
            status.textContent = progress.error || (progress.skipped ? `未应用：${progress.skip_notes?.[0]?.reason || '已跳过'}` : '拼贴已应用。');
            finished = true;
            break;
          }
          await delay(1000);
        }
        if (!finished && dialog.open) status.textContent = '等待超时，请到任务页确认。';
      } else status.textContent = '已撤销拼贴。';
      if (dialog.open) protectedCover = await readSource();
    } catch (error) {
      if (dialog.open) status.textContent = error.message;
    } finally {
      if (dialog.open) { apply.disabled = protectedCover || !objectURL; revert.disabled = false; }
    }
  };
  apply.onclick = () => mutate('run');
  revert.onclick = () => mutate('revert');
  try {
    protectedCover = await readSource();
    const blob = await api(`${base}/preview?${query}`, { signal: controller.signal }, response => response.blob());
    if (!dialog.open) return;
    objectURL = URL.createObjectURL(blob);
    image.src = objectURL;
    image.hidden = false;
    apply.disabled = protectedCover;
    status.textContent = protectedCover ? '当前自定义封面会保留；这里只预览。' : '预览已就绪。';
  } catch (error) {
    if (dialog.open) status.textContent = `预览未完成：${error.message}`;
  } finally {
    if (dialog.open) revert.disabled = false;
  }
}

// 展示层与 store.CleanDisplayName 保持一致；不要用于编辑值、路径或播放身份。
function cleanDisplayName(value) {
  return String(value || '').trim().replace(/[ ._-]+CD[1-9][0-9]*$/i, '').trim();
}

function movieDisplayTitle(item) {
  for (const value of [item.Name, item.Title, item.Number]) {
    const name = cleanDisplayName(value);
    if (name) return name;
  }
  const base = String(item.source_path || '').replace(/\\/g, '/').split('/').pop() || '';
  return cleanDisplayName(base.replace(/\.[^.]*$/, ''));
}

/* ---------------------------------------------------------------- 媒体墙 */
function wallCard(item, layout = 'poster') {
  const title = movieDisplayTitle(item) || '—';
  // *Card 布局把标题压在图片底部；其余布局把标题放在图片之外。
  const thumb = layout === 'thumb' || layout === 'thumbCard';
  const caption = layout === 'posterCard' || layout === 'thumbCard';
  if (item.Status === 'pending' || item.maintenance === 'index_recovery') {
    const status = item.maintenance === 'index_recovery' ? 'index_recovery' : item.last_scrape_at || item.last_scrape_error ? 'needs_attention' : 'unscraped';
    const action = { index_recovery: '恢复索引', needs_attention: '核对刮削', unscraped: '编辑元数据' }[status];
    const reason = status === 'index_recovery' ? '索引待恢复' : STATUS_TEXT[status];
    const label = `<span class="wall-title" title="${esc(title)}">${esc(title)}</span><small>${reason} · ${action}</small>`;
    return `<button type="button" class="wall-card pending-card${thumb ? ' is-thumb' : ''}${caption ? ' has-caption' : ''}" data-edit-pending="${item.id}" data-maintenance="${status}" aria-label="${action}：${esc(title)}">
      <span class="wall-poster${thumb ? ' is-thumb' : ''}">${caption ? `<span class="wall-caption">${label}</span>` : `<span class="wall-path" aria-hidden="true"><span class="wall-path-mark">${icon('film')}</span><span class="wall-path-text">${esc(title)}</span></span>`}</span>
      ${caption ? '' : `<span class="wall-meta">${label}</span>`}
    </button>`;
  }
  const posterKind = thumb
    ? (item.ImageTags?.Thumb ? 'Thumb' : item.BackdropImageTags?.length ? 'Backdrop' : item.ImageTags?.Primary ? 'Primary' : 'Thumb')
    : (item.ImageTags?.Primary ? 'Primary' : 'Thumb');
  const posterWidth = thumb ? 320 : 200;
  if (item.Type === 'BoxSet') {
    const poster = embyImageURL(item, posterKind, posterWidth);
    const srcset = poster ? `${poster} 1x, ${embyImageURL(item, posterKind, posterWidth * 2)} 2x` : '';
    const sub = Number.isInteger(item.ChildCount) ? `${item.ChildCount} 部影片` : '查看影片';
    return `<button type="button" class="wall-card collection-card${thumb ? ' is-thumb' : ''}${caption ? ' has-caption' : ''}" data-collection="${esc(item.Id)}" aria-label="打开合集：${esc(title)}">
      <span class="wall-poster${thumb ? ' is-thumb' : ''}">${poster ? `<img loading="lazy" src="${esc(poster)}" srcset="${esc(srcset)}" alt="">` : `<span class="collection-placeholder" aria-hidden="true">${icon('library')}</span>`}<span class="collection-mark">合集</span>${caption ? `<span class="wall-caption"><span class="wall-title" title="${esc(title)}">${esc(title)}</span><small>${esc(sub)}</small></span>` : ''}</span>
      ${caption ? '' : `<span class="wall-meta"><span class="wall-title" title="${esc(title)}">${esc(title)}</span><small>${esc(sub)}</small></span>`}
    </button>`;
  }
  const ud = item.UserData || {};
  const poster = embyImageURL(item, posterKind, posterWidth);
  const srcset = poster ? `${poster} 1x, ${embyImageURL(item, posterKind, posterWidth * 2)} 2x` : '';
  const progress = item.RunTimeTicks > 0 && ud.PlaybackPositionTicks > 0
    ? Math.min(100, Math.round(ud.PlaybackPositionTicks / item.RunTimeTicks * 100)) : 0;
  const subtitle = esc(item.ProductionYear || '');
  const selected = typeof wallState !== 'undefined' && wallState?.translateSelection?.has(String(item.Id)) ? ' checked' : '';
  const titleButton = `<button type="button" class="wall-title" data-open="${esc(item.Id)}" title="${esc(title)}">${esc(title)}</button>`;
  return `<article class="wall-card${thumb ? ' is-thumb' : ''}${caption ? ' has-caption' : ''}" data-play="${esc(item.Id)}">
    <div class="wall-poster${thumb ? ' is-thumb' : ''}">
      ${poster ? `<img loading="lazy" src="${esc(poster)}" srcset="${esc(srcset)}" alt="">` : `<span class="wall-path" aria-hidden="true"><span class="wall-path-mark">${icon('film')}</span><span class="wall-path-text">${esc(title)}</span></span>`}
      <div class="wall-badges">${ud.Played ? `<span class="wall-badge played" role="img" aria-label="已看" title="已看">${icon('check')}</span>` : ''}${ud.IsFavorite ? '<span class="wall-badge fav" role="img" aria-label="已收藏" title="已收藏">♥</span>' : ''}${item.PartCount > 1 ? `<span class="wall-badge multi">${item.PartCount} 段</span>` : ''}</div>
      ${progress ? `<div class="wall-progress"><i style="width:${progress}%"></i></div>` : ''}
      ${me?.is_admin ? `<label class="wall-select"><input type="checkbox" data-translate-select="${esc(item.Id)}" aria-label="选择翻译：${esc(title)}"${selected}>选择</label>` : ''}
      <div class="wall-actions"><button class="icon-btn" data-more="${esc(item.Id)}" aria-haspopup="menu" aria-expanded="false" aria-label="更多操作：${esc(title)}" title="更多操作">${icon('more')}</button></div>
      <button class="wall-play" data-quickplay="${esc(item.Id)}" aria-label="直接播放" title="直接播放">${icon('play')}</button>
      ${caption ? `<div class="wall-caption">${titleButton}<small>${subtitle}</small></div>` : ''}
    </div>
    ${caption ? '' : `<div class="wall-meta">${titleButton}<small>${subtitle}</small></div>`}
  </article>`;
}

const WALL_PAGE_SIZE = 100;
const WALL_STATUS_TEXT = { favorite: '收藏', played: '已看', unplayed: '未看' };
// 布局偏好：Emby 有六种布局并存服务端 CustomPrefs；这里只做网格/列表两种，
// 存 localStorage（个人偏好，不进 URL），避免和可分享的筛选状态搅在一起。
const WALL_LAYOUT_KEY = 'emby_wall_layout';
const WALL_LAYOUT_TEXT = {
  poster: '海报', posterCard: '海报卡片', thumb: '缩略图', thumbCard: '缩略图卡片', list: '列表'
};
// 旧版本存的是 grid；升级后映射回 poster，不让老用户掉回默认值。
function wallLayout() {
  const saved = localStorage.getItem(WALL_LAYOUT_KEY);
  if (saved === 'grid') return 'poster';
  return Object.prototype.hasOwnProperty.call(WALL_LAYOUT_TEXT, saved) ? saved : 'poster';
}
// 筛选后整页重绘会丢焦点；记录触发控件选择器，重绘后还原（P1-9）。
let pendingWallFocus = '';
let wallState = null;
let wallGen = 0; // 列表请求代号，单调递增；用于丢弃被新搜索/筛选作废的过期响应

/* ------------------------------------------------------------ 卡片操作菜单 */
// Emby 的库页把卡片操作收在悬浮菜单里，右键唤起的是同一份菜单（librarybrowser）。
// 这里用一个「更多」按钮 + 卡片右键共用菜单，避免卡片右上角堆图标。
let cardMenu = null; // { el, trigger, outside }
function cardMenuCommands(item) {
  const commands = [
    { key: 'detail', label: '打开详情', name: 'film', run: () => openDetail(item) },
    { key: 'play', label: Number(item.UserData?.PlaybackPositionTicks) > 0 ? '继续播放' : '播放', name: 'play', run: () => openPlayer(item) }
  ];
  if (!me?.is_admin) return commands;
  const id = String(item.Id);
  commands.push(
    { key: 'probe', label: '探测媒体信息', name: 'probe', run: () => probeItem(id) },
    { key: 'reread', label: '重读源', name: 'refresh', run: async () => {
      try { const r = await api('/items/' + id + '/reread', { method: 'POST' }); toast(`状态已更新：${STATUS_TEXT[r.status] || r.status}`); refreshPage(pageItems, pageGen); }
      catch (e) { toast(e.message, 'error'); }
    } },
    { key: 'delete', label: '删除索引', name: 'trash', danger: true, run: async () => {
      if (!confirm('删除该影片索引？如已启用删除 Webhook，接收端可能同时删除远端整个目录，且无法撤销。继续？')) return;
      try { await deleteIndexedItem(id); refreshPage(pageItems, pageGen); }
      catch (e) { toast(e.message, 'error'); }
    } }
  );
  return commands;
}

function closeCardMenu(focusBack = false) {
  if (!cardMenu) return;
  const { el, trigger, outside } = cardMenu;
  cardMenu = null;
  document.removeEventListener('pointerdown', outside, true);
  window.removeEventListener('resize', closeCardMenuProxy);
  el.remove();
  trigger?.setAttribute('aria-expanded', 'false');
  if (focusBack && trigger) trigger.focus();
}
function closeCardMenuProxy() { closeCardMenu(false); }

function openCardMenu(item, { trigger = null, x = null, y = null } = {}) {
  closeCardMenu(false);
  const el = document.createElement('div');
  el.className = 'card-menu';
  el.id = 'card-menu';
  el.setAttribute('role', 'menu');
  el.setAttribute('aria-label', '卡片操作');
  el.innerHTML = cardMenuCommands(item).map(command =>
    `<button type="button" role="menuitem" data-card-action="${command.key}"${command.danger ? ' data-danger' : ''}>${icon(command.name)}<span>${esc(command.label)}</span></button>`).join('');
  document.body.appendChild(el);
  trigger?.setAttribute('aria-expanded', 'true');
  const rect = trigger?.getBoundingClientRect();
  const width = el.offsetWidth, height = el.offsetHeight;
  const anchored = x === null || y === null;
  let left = anchored ? rect.right - width : x;
  let top = anchored ? rect.bottom + 6 : y;
  left = Math.max(8, Math.min(left, window.innerWidth - width - 8));
  top = Math.max(8, Math.min(top, window.innerHeight - height - 8));
  el.style.left = `${left}px`;
  el.style.top = `${top}px`;
  const outside = event => { if (!el.contains(event.target)) closeCardMenu(false); };
  document.addEventListener('pointerdown', outside, true);
  window.addEventListener('resize', closeCardMenuProxy);
  el.addEventListener('keydown', event => {
    const items = [...el.querySelectorAll('[role="menuitem"]')];
    const index = items.indexOf(document.activeElement);
    if (event.key === 'Escape') { event.preventDefault(); closeCardMenu(true); return; }
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      const step = event.key === 'ArrowDown' ? 1 : -1;
      items[(index + step + items.length) % items.length]?.focus();
      return;
    }
    if (event.key === 'Home' || event.key === 'End') { event.preventDefault(); items[event.key === 'Home' ? 0 : items.length - 1]?.focus(); return; }
    if (event.key === 'Tab') closeCardMenu(false);
  });
  const commands = cardMenuCommands(item);
  el.querySelectorAll('[data-card-action]').forEach(button => button.addEventListener('click', () => {
    const command = commands.find(c => c.key === button.dataset.cardAction);
    closeCardMenu(false);
    void command?.run();
  }));
  cardMenu = { el, trigger, outside };
  el.querySelector('[role="menuitem"]')?.focus();
}

async function pageItems() {
  const gen = pageGen;
  const requestGen = ++wallGen; // 必须在 /libraries 之前作废同导航内的旧筛选请求
  if (typeof stopTranslationPolling === 'function') stopTranslationPolling();
  stopProbePolling();
  stopLogsPolling();
  stopScanPolling();
  wallState = null;
  const params = new URLSearchParams(location.search);
  const view = params.get('view') === 'collections' || params.get('collection') ? 'collections' : 'movies';
  const collectionList = view === 'collections' && !params.get('collection');
  // 收藏从「状态」里独立出来：Emby 的过滤器是「播放状态」「收藏」两个维度可以同时生效。
  if (params.get('status') === 'favorite') {
    params.delete('status');
    params.set('favorite', '1');
    history.replaceState(history.state, '', location.pathname + '?' + params.toString() + location.hash);
  }
  const maintenanceFilters = [['pending', '全部未刮削'], ['unscraped', '从未刮削'], ['needs_attention', '刮削失败／待确认'], ['index_recovery', '索引待恢复']];
  const pending = view === 'movies' && typeof me !== 'undefined' && me?.is_admin
    ? (maintenanceFilters.find(([key]) => key === params.get('status'))?.[0] || '') : '';
  const status = !collectionList && ['played', 'unplayed'].includes(params.get('status')) ? params.get('status') : '';
  const favorite = !collectionList && !pending && params.get('favorite') === '1';
  if (!pending && !status && params.has('status')) { params.delete('status'); history.replaceState(history.state, '', location.pathname + (params.toString() ? '?' + params.toString() : '') + location.hash); }
  const search = params.get('search') || '';
  // 合集侧（列表与成员）只提供标题升降序，避免和影片默认的「最近入库」互相穿插。
  const collectionView = view === 'collections';
  let layout = wallLayout();
  let sort = collectionView ? (params.get('sort') === 'title-desc' ? 'title-desc' : 'title') : (params.get('sort') || 'datecreated');
  let order = params.get('order') || (sort === 'title' || sort === 'title-desc' ? (sort === 'title-desc' ? 'desc' : 'asc') : 'desc');
  if (collectionView && (params.has('sort') || params.has('order')) && !['title', 'title-desc'].includes(params.get('sort') || '')) {
    params.delete('sort'); params.delete('order');
    history.replaceState(history.state, '', location.pathname + (params.toString() ? '?' + params.toString() : '') + location.hash);
  }
  const requestedLib = params.get('library_id') || '';
  if (requestedLib === 'boxsets') {
    params.delete('library_id'); params.set('view', 'collections');
    history.replaceState(history.state, '', location.pathname + '?' + params.toString() + location.hash);
    return pageItems();
  }
  // 单库书签先验证可见性；切到「全部库」时也先加载筛选栏，以恢复原控件焦点。
  const loadLibraries = async () => ((await embyRequest(embyUserPath() + '/Views')).Items || [])
    .filter(lib => lib.CollectionType !== 'boxsets' && lib.Id !== 'boxsets');
  const libraryFocus = typeof pendingWallFocus !== 'undefined' && ['[data-lib=""]', '#item-lib'].includes(pendingWallFocus);
  const waitForLibraries = view === 'movies' && (requestedLib || libraryFocus);
  const libraries = waitForLibraries ? await loadLibraries() : [];
  if (gen !== pageGen || requestGen !== wallGen) return;
  const libraryID = libraries.some(lib => String(lib.Id) === requestedLib) ? requestedLib : '';
  if (requestedLib && !libraryID) {
    params.delete('library_id');
    history.replaceState(history.state, '', location.pathname + (params.toString() ? '?' + params.toString() : '') + location.hash);
  }
  const activeLib = libraries.find(lib => String(lib.Id) === libraryID);
  // 实体筛选（详情抽屉里点演员/类型/厂商/合集跳过来的），单值，URL 可见且可一键清除。
  const entity = view === 'collections'
    ? (params.get('collection') ? ['collection', '合集', params.get('collection')] : null)
    : (ENTITY_PARAMS.map(([key, label]) => [key, label, params.get(key) || '']).find(item => item[2]) || null);
  let collection = null;
  if (view === 'collections' && entity?.[0] === 'collection') {
    const id = entity[2].startsWith('boxset:') ? entity[2] : entityIdOf('boxset', entity[2]);
    collection = await embyRequest(embyUserPath() + '/Items/' + encodeURIComponent(id));
    if (gen !== pageGen || requestGen !== wallGen) return;
  }
  wallState = {
    view, layout, favorite, collection, status, pending, search, sort, order, libraryID, libraryName: activeLib ? activeLib.Name : '',
    entity, offset: 0, total: 0, loading: false, failed: false, done: false, items: []
  };

  wallState.translateSelection = new Set();
  // 播放筛选走 Emby；未刮削（含待处理）只走管理接口。
  const pills = [
    ['', '全部'],
    ['unplayed', '未看'],
    ['played', '已看']
  ];
  // Emby 的筛选托盘把「当前生效的筛选」显示成一排可移除气泡；这里同构：
  // 状态/媒体库/搜索各自一枚，点 × 只清掉自己那一个维度。
  const activeFilters = [
    libraryID && activeLib ? { key: 'library', label: `媒体库：${activeLib.Name}` } : null,
    status ? { key: 'status', label: `状态：${WALL_STATUS_TEXT[status]}` } : null,
    favorite ? { key: 'favorite', label: '收藏：仅收藏' } : null,
    search ? { key: 'search', label: `搜索：${search}` } : null
  ].filter(Boolean);
  const filterChip = ({ key, label }) => `<button type="button" class="filter-chip filter-chip-btn" data-filter-clear="${key}" aria-label="清除筛选：${esc(label)}">${esc(label)}<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><path d="m6 6 12 12M18 6 6 18"/></svg></button>`;
  const sorts = collectionView ? [['title', '标题 A–Z'], ['title-desc', '标题 Z–A']]
    : [['datecreated', '最近入库'], ['title', '标题'], ['year', '年份'], ['communityrating', '评分']];
  // 库少时平铺成 Tab，库多（>8）转下拉，避免筛选行被撑爆。
  const libFilter = libraries => libraries.length <= 8
    ? `<button class="pill ${libraryID === '' ? 'is-active' : ''}" data-lib="" aria-pressed="${libraryID === ''}">全部库</button>` +
      libraries.map(lib => `<button class="pill ${libraryID === String(lib.Id) ? 'is-active' : ''}" data-lib="${esc(lib.Id)}" aria-pressed="${libraryID === String(lib.Id)}">${esc(lib.Name)}</button>`).join('')
    : `<select id="item-lib" aria-label="媒体库"><option value="">全部库</option>${libraries.map(lib =>
        `<option value="${esc(lib.Id)}" ${libraryID === String(lib.Id) ? 'selected' : ''}>${esc(lib.Name)}</option>`).join('')}</select>`;
  content.innerHTML = `
    <section class="panel media-wall" aria-labelledby="page-title">
      <nav class="filters wall-view-switch" aria-label="媒体类型"><button type="button" class="pill ${view === 'movies' ? 'is-active' : ''}" data-wall-view="movies" aria-pressed="${view === 'movies'}">影片</button><button type="button" class="pill ${view === 'collections' ? 'is-active' : ''}" data-wall-view="collections" aria-pressed="${view === 'collections'}">合集</button></nav>
      ${collection ? `<div class="collection-heading"><button type="button" class="btn" id="collection-back">← 返回合集</button><div><h3 id="collection-title">${esc(collection.Name)}</h3><p>${Number.isInteger(collection.ChildCount) ? `${collection.ChildCount} 部影片 · ` : ''}选择影片查看详情或播放</p></div>${me?.is_admin ? '<button type="button" class="btn" id="collection-cover-manage">封面管理</button>' : ''}</div>` : ''}
      ${view === 'movies' ? `<div id="wall-library-filters" class="filters"${waitForLibraries && !libraries.length ? ' hidden' : ''}>${waitForLibraries ? (libraries.length ? libFilter(libraries) : '') : '<span class="hint" role="status">正在加载媒体库筛选…</span>'}</div>` : ''}
      ${entity && !collection ? `<div class="filters"><span class="filter-chip">${esc(entity[1])}：${esc(entity[2])}
        <button class="chip-x" id="entity-clear" title="清除该筛选" aria-label="清除筛选"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><path d="m6 6 12 12M18 6 6 18"/></svg></button></span></div>` : ''}
      <search class="filters wall-toolbar" aria-label="媒体搜索与显示">
        <input id="item-search" aria-label="搜索媒体" placeholder="搜索标题 / 番号 / 原名" value="${esc(search)}">
        <details class="wall-display"${typeof pendingWallFocus !== 'undefined' && (pendingWallFocus === '#item-sort' || pendingWallFocus === '#item-order') ? ' open' : ''}>
          <summary>排序与布局</summary>
          <div class="wall-display-options">
            <select id="item-sort" aria-label="排序方式">${sorts.map(([value, label]) => `<option value="${value}" ${sort === value ? 'selected' : ''}>${esc(label)}</option>`).join('')}</select>
            <button type="button" class="btn btn-sm" id="item-order" aria-label="排序方向：${order === 'asc' ? '升序' : '降序'}" title="切换排序方向">${order === 'asc' ? '↑ 升序' : '↓ 降序'}</button>
            <select id="item-layout" aria-label="布局">${Object.entries(WALL_LAYOUT_TEXT).map(([value, label]) => `<option value="${value}" ${layout === value ? 'selected' : ''}>${esc(label)}</option>`).join('')}</select>
          </div>
        </details>
      </search>
      ${activeFilters.length ? `<div class="filters wall-active-filters" id="wall-active-filters" aria-label="当前筛选">${activeFilters.map(filterChip).join('')}</div>` : ''}
      ${collectionList ? '' : `<div class="filters wall-status-filters">
        <div class="pill-group" role="group" aria-label="播放状态">
          ${pills.map(([value, label]) => `<button class="pill ${!pending && status === value ? 'is-active' : ''}" data-status="${value}" aria-pressed="${!pending && status === value}">${esc(label)}</button>`).join('')}
        </div>
        ${pending ? '' : `<div class="pill-group" role="group" aria-label="收藏">
          <button class="pill ${favorite ? 'is-active' : ''}" data-favorite="1" aria-pressed="${favorite}">仅收藏</button>
        </div>`}
        ${view === 'movies' && typeof me !== 'undefined' && me?.is_admin ? `<button type="button" class="pill ${pending ? 'is-active' : ''}" data-status="pending" aria-pressed="${!!pending}">待处理</button>` : ''}
      </div>`}
      ${pending ? `<div class="filters" role="group" aria-label="待处理分类">${maintenanceFilters.map(([value, label]) => `<button type="button" class="pill ${pending === value ? 'is-active' : ''}" data-maintenance-filter="${value}" aria-pressed="${pending === value}">${esc(label)}</button>`).join('')}</div>` : ''}
      <div id="probe-progress" class="probe-progress" hidden>
        <div class="scan-progress-head"><strong id="probe-progress-title">探测中…</strong><span id="probe-progress-count"></span></div>
        <progress class="task-progress-fill" id="probe-progress-fill" max="100" aria-labelledby="probe-progress-title" aria-describedby="probe-progress-count">媒体信息探测进度</progress>
        <small id="probe-progress-detail"></small>
        <details id="probe-failures" hidden><summary>失败样例</summary><ul></ul></details>
      </div>
      <div id="probe-progress-announcement" class="sr-only" role="status" aria-atomic="true"></div>
      ${collectionView ? '' : `<details class="disclosure wall-maintenance"><summary class="disclosure-summary">批量维护与翻译</summary><div class="disclosure-body">
<button class="btn" id="wall-scrape">未刮削与需处理：打开刮削管理</button>
<button class="btn" id="probe-media" title="调用系统 ffprobe 读取码率/分辨率/编码等真实参数并写回 NFO（与扫库相互独立）">${icon('probe')}<span>探测媒体信息</span></button>
      ${typeof me !== 'undefined' && me?.is_admin ? `<div class="filters"><button type="button" class="btn" id="wall-translate-toggle" aria-expanded="false" aria-controls="wall-translate-panel">选择影片仅翻译</button><span id="wall-translate-count" role="status">已选 0 部（最多1000）</span></div><section id="wall-translate-panel" hidden>${translationWidget('wall-translate')}</section>` : ''}
        <p class="hint">扫描会跳过非 HTTP(S) 来源的 .strm 文件。</p>
      </div></details>`}
      <p class="hint wall-count" id="wall-count"></p>
      <div class="wall wall-layout-${layout}${layout === 'list' ? ' wall-list' : ''}" id="wall"></div>
      <div id="wall-empty"></div>
      <div id="wall-more" class="wall-more"></div>
    </section>`;
  if (typeof pendingWallFocus !== 'undefined' && pendingWallFocus) {
    const target = document.querySelector(pendingWallFocus);
    if (target && typeof target.focus === 'function') target.focus();
    pendingWallFocus = '';
  }

  // 离散筛选（状态/库/排序）压入历史，浏览器前进/后退可逐步回退到上一个筛选组合。
  // 始终保留 hash，否则一次筛选就会让「刷新」离开媒体墙页。
  const queryURL = qs => location.pathname + (qs.toString() ? '?' + qs.toString() : '') + location.hash;
  const pushQuery = qs => history.pushState({}, '', queryURL(qs));
  const replaceQuery = qs => history.replaceState({}, '', queryURL(qs));
  // 影片/合集切换：只改 view（离开合集时清掉 collection），保留搜索关键词。
  document.querySelectorAll('[data-wall-view]').forEach(button => {
    const target = button.dataset.wallView;
    if (target === view) return;
    button.addEventListener('click', () => {
      const qs = new URLSearchParams(location.search);
      qs.delete('status');
      qs.delete('scrape');
      qs.delete('collection');
      if (target === 'collections') qs.set('view', 'collections'); else qs.delete('view');
      // 影片和合集的排序字段不通用，切换时清掉排序参数回到各自默认。
      qs.delete('sort'); qs.delete('order');
      pendingWallFocus = '[data-wall-view="' + target + '"]';
      pushQuery(qs);
      refreshPage(pageItems, gen);
    });
  });
  // 返回合集列表：优先用历史回退拿回进入前的筛选，没有可回退的历史就直接清参数。
  document.querySelector('#collection-cover-manage')?.addEventListener('click', () => {
    void openCoverDialog({ name: collection.Name, collection: collection.Name, refresh: () => refreshPage(pageItems, gen) });
  });
  document.querySelector('#collection-back')?.addEventListener('click', () => {
    if (history.state && history.state.wallFromCollections) { history.back(); return; }
    const qs = new URLSearchParams(location.search);
    qs.delete('collection');
    qs.set('view', 'collections');
    pendingWallFocus = '#item-search';
    history.replaceState({}, '', location.pathname + '?' + qs.toString() + '#items');
    refreshPage(pageItems, gen);
  });
  // 播放状态与收藏是两个独立维度，可以同时生效（Emby 的过滤器也是并列勾选）。
  document.querySelectorAll('.pill[data-status]').forEach(button => button.addEventListener('click', () => {
    const qs = new URLSearchParams(location.search);
    const value = button.dataset.status;
    if (!value || qs.get('status') === value) qs.delete('status'); else qs.set('status', value);
    if (value === 'pending') qs.delete('favorite');
    else if (!pending) qs.delete('search');
    // 选中状态时清掉旧的 scrape 参数（早期书签可能两个都在）。
    qs.delete('scrape');
    pendingWallFocus = '[data-status="' + (qs.get('status') || '') + '"]';
    pushQuery(qs);
    refreshPage(pageItems, gen);
  }));
  document.querySelectorAll('[data-maintenance-filter]').forEach(button => button.addEventListener('click', () => {
    const value = button.dataset.maintenanceFilter;
    if (pending === value) return;
    const qs = new URLSearchParams(location.search);
    qs.set('status', value);
    pendingWallFocus = `[data-maintenance-filter="${value}"]`;
    pushQuery(qs);
    refreshPage(pageItems, gen);
  }));
  document.querySelectorAll('[data-favorite]').forEach(button => button.addEventListener('click', () => {
    const qs = new URLSearchParams(location.search);
    if (favorite) qs.delete('favorite'); else qs.set('favorite', '1');
    pendingWallFocus = '[data-favorite]';
    pushQuery(qs);
    refreshPage(pageItems, gen);
  }));
  // 库筛选 Tab：与状态/搜索/排序叠加，只动 library_id 一个参数。
  const bindLibraryFilters = () => {
    document.querySelectorAll('.pill[data-lib]').forEach(button => button.addEventListener('click', () => {
      const qs = new URLSearchParams(location.search);
      const value = button.dataset.lib;
      if (value) { qs.set('library_id', value); qs.delete('collection'); } else qs.delete('library_id');
      pendingWallFocus = '[data-lib="' + (qs.get('library_id') || '') + '"]';
      pushQuery(qs);
      refreshPage(pageItems, gen);
    }));
    const libSelect = document.querySelector('#item-lib');
    if (libSelect) libSelect.addEventListener('change', () => {
      const qs = new URLSearchParams(location.search);
      if (libSelect.value) { qs.set('library_id', libSelect.value); qs.delete('collection'); } else qs.delete('library_id');
      pendingWallFocus = '#item-lib';
      pushQuery(qs);
      refreshPage(pageItems, gen);
    });
  };
  if (waitForLibraries) bindLibraryFilters();
  const searchInput = document.querySelector('#item-search');
  searchInput.addEventListener('input', debounce(() => {
    // 切页或同页重建之后，旧搜索延时不能改URL或复活新观察器。
    if (gen !== pageGen || document.querySelector('#item-search') !== searchInput) return;
    const q = new URLSearchParams(location.search);
    const value = searchInput.value.trim();
    if (value) q.set('search', value); else q.delete('search');
    // 搜索输入用 replace：逐字输入不该产生大量历史记录。
    replaceQuery(q);
    wallState.search = value;
    reloadWall();
  }));
  const sortSelect = document.querySelector('#item-sort');
  if (sortSelect) sortSelect.addEventListener('change', () => {
    const q = new URLSearchParams(location.search);
    q.set('sort', sortSelect.value);
    q.delete('order');
    pendingWallFocus = '#item-sort';
    pushQuery(q);
    refreshPage(pageItems, gen);
  });
  // 排序方向与排序字段分开维护（对应 Emby 的 SortBy + SortOrder 两个维度）：
  // 合集只有「标题正/逆序」一维，切 sort；影片切 order，URL 里始终可回显。
  // 布局切换只重绘已加载的卡片并记住偏好，不重发列表请求（Emby 的布局菜单同样是纯前端切换）。
  const layoutSelect = document.querySelector('#item-layout');
  if (layoutSelect) layoutSelect.addEventListener('change', () => {
    const next = layoutSelect.value;
    if (!Object.prototype.hasOwnProperty.call(WALL_LAYOUT_TEXT, next) || next === layout) return;
    localStorage.setItem(WALL_LAYOUT_KEY, next);
    layout = next;
    if (wallState) wallState.layout = next;
    repaintWall();
    layoutSelect.focus();
  });
  const orderButton = document.querySelector('#item-order');
  if (orderButton) orderButton.addEventListener('click', () => {
    const q = new URLSearchParams(location.search);
    if (collectionView) q.set('sort', sort === 'title' ? 'title-desc' : 'title');
    else q.set('order', order === 'asc' ? 'desc' : 'asc');
    pendingWallFocus = '#item-order';
    pushQuery(q);
    refreshPage(pageItems, gen);
  });
  const entityClear = document.querySelector('#entity-clear');
  if (entityClear) entityClear.addEventListener('click', () => {
    const qs = new URLSearchParams(location.search);
    ENTITY_PARAMS.forEach(([key]) => qs.delete(key));
    pushQuery(qs);
    refreshPage(pageItems, gen);
  });
  // 气泡只清自己那一维，焦点回到对应控件而不是整页顶部。
  document.querySelectorAll('[data-filter-clear]').forEach(button => {
    button.addEventListener('click', () => {
      const key = { library: 'library_id', status: 'status', favorite: 'favorite', search: 'search' }[button.dataset.filterClear];
      const qs = new URLSearchParams(location.search);
      qs.delete(key);
      pendingWallFocus = { library_id: libraries.length <= 8 ? '[data-lib=""]' : '#item-lib', status: '[data-status=""]', favorite: '[data-favorite]', search: '#item-search' }[key];
      pushQuery(qs);
      refreshPage(pageItems, gen);
    });
  });
  document.querySelector('#wall-scrape')?.addEventListener('click', () => navigatePage('scrape'));
  const probeButton = document.querySelector('#probe-media');
  if (probeButton) probeButton.addEventListener('click', runProbeAll);
  // 管理任务仅在用户展开维护区时恢复观察，不污染正常浏览抓包。
  document.querySelector('.wall-maintenance')?.addEventListener('toggle', event => {
    if (event.currentTarget.open) startProbePolling(); else stopProbePolling();
  });
  const batchTranslate = document.querySelector('#wall-translate');
  if (batchTranslate && typeof me !== 'undefined' && me?.is_admin) {
    const sourceWall = wallState;
    let submittedWall = null;
    mountTranslation(batchTranslate, () => {
      submittedWall = wallGen;
      return { movie_ids: [...sourceWall.translateSelection] };
    }, () => wallState === sourceWall && document.querySelector('#wall-translate') === batchTranslate,
    () => { if (wallState === sourceWall && wallGen === submittedWall) reloadWall(); });
    document.querySelector('#wall-translate-toggle').addEventListener('click', event => {
      const panel = document.querySelector('#wall-translate-panel');
      panel.hidden = !panel.hidden;
      event.currentTarget.setAttribute('aria-expanded', String(!panel.hidden));
      document.querySelector('#wall').classList.toggle('is-selecting', !panel.hidden);
    });
  }
  // 事件委托：卡片按页追加，统一在容器上处理，避免每页重新绑定。
  document.querySelector('#wall').addEventListener('click', event => {
    const pendingCard = event.target.closest('[data-edit-pending]');
    if (pendingCard) {
      void openMaintenanceDetail({ id: pendingCard.dataset.editPending }, pendingCard.dataset.maintenance || true);
      return;
    }
    const selection = event.target.closest('[data-translate-select], .wall-select');
    if (selection) {
      event.stopPropagation();
      const input = selection.matches?.('input') ? selection : selection.querySelector?.('input');
      if (!input || !wallState?.translateSelection) return;
      if (input.checked) {
        if (wallState.translateSelection.size >= 1000) { input.checked = false; toast('每批最多选择1000部', 'error'); return; }
        wallState.translateSelection.add(input.dataset.translateSelect);
      } else wallState.translateSelection.delete(input.dataset.translateSelect);
      document.querySelector('#wall-translate-count').textContent = `已选 ${wallState.translateSelection.size} 部（最多1000）`;
      return;
    }
    const more = event.target.closest('[data-more]');
    if (more) {
      event.stopPropagation();
      const target = wallState.items.find(m => String(m.Id) === more.dataset.more);
      if (target) openCardMenu(target, { trigger: more });
      return;
    }
    // hover 播放图标 = 快捷播放；点卡片其它位置 = 打开详情抽屉。
    const quick = event.target.closest('[data-quickplay]');
    if (quick) {
      event.stopPropagation();
      const target = wallState.items.find(m => String(m.Id) === quick.dataset.quickplay);
      if (target) openPlayer(target);
      return;
    }
    const open = event.target.closest('[data-open]');
    if (open) {
      event.stopPropagation();
      const target = wallState.items.find(m => String(m.Id) === open.dataset.open);
      if (target) openDetail(target);
      return;
    }
    const collectionCard = event.target.closest('[data-collection]');
    if (collectionCard) {
      event.stopPropagation();
      const qs = new URLSearchParams();
      qs.set('view', 'collections');
      qs.set('collection', collectionCard.dataset.collection);
      pendingWallFocus = '#item-search';
      history.pushState({ wallFromCollections: true }, '', location.pathname + '?' + qs.toString() + '#items');
      refreshPage(pageItems, gen);
      return;
    }
    const card = event.target.closest('.wall-card');
    if (!card) return;
    const item = wallState.items.find(m => String(m.Id) === card.dataset.play);
    if (item) openDetail(item);
  });
  // 右键与「更多」按钮共用同一菜单；右键位置贴指针，按钮位置贴卡片角。
  document.querySelector('#wall').addEventListener('contextmenu', event => {
    const card = event.target.closest('.wall-card[data-play]');
    if (!card) return;
    const target = wallState?.items.find(m => String(m.Id) === card.dataset.play);
    if (!target) return;
    event.preventDefault();
    openCardMenu(target, { trigger: card.querySelector('[data-open]'), x: event.clientX, y: event.clientY });
  });
  const firstPage = loadWallPage();
  if (view === 'movies' && !waitForLibraries) {
    const state = wallState;
    const filters = document.querySelector('#wall-library-filters');
    // 搜索只更新列表，不替换筛选栏；换页或重建媒体墙才使这批筛选作废。
    void loadLibraries().catch(() => null).then(result => {
      if (gen !== pageGen || state !== wallState) return;
      if (result === null) {
        filters.innerHTML = '<span class="hint" role="status">暂时无法加载媒体库筛选</span>';
      } else {
        filters.hidden = !result.length;
        filters.innerHTML = result.length ? libFilter(result) : '';
        if (result.length) bindLibraryFilters();
      }
    });
  }
  await firstPage;
}

// reloadWall 只重置列表并重新拉取，保留筛选栏与搜索框焦点（搜索输入走此路径，避免整页重渲染打断输入）。
function reloadWall() {
  if (!wallState) return;
  closeCardMenu(false);
  wallGen += 1; // 作废尚未返回的旧请求
  // 已显式展开维护区时，搜索换代同步恢复管理观察；正常浏览不启动。
  if (document.querySelector('.wall-maintenance')?.open) startProbePolling();
  wallState.offset = 0;
  wallState.total = 0;
  wallState.items = [];
  wallState.translateSelection?.clear();
  const selectedCount = document.querySelector('#wall-translate-count');
  if (selectedCount) selectedCount.textContent = '已选 0 部（最多1000）';
  wallState.done = false;
  wallState.loading = false;
  wallState.failed = false;
  const wall = document.querySelector('#wall');
  if (wall) wall.innerHTML = '';
  const emptyBox = document.querySelector('#wall-empty');
  if (emptyBox) emptyBox.innerHTML = '';
  const more = document.querySelector('#wall-more');
  if (more) more.textContent = '';
  loadWallPage();
}

// wallMaybeLoadMore 在哨兵接近视口时加载下一页（无限滚动）。
function wallMaybeLoadMore(buffer = 600) {
  if (!wallState || wallState.loading || wallState.failed || wallState.done) return;
  const more = document.querySelector('#wall-more');
  if (!more) return;
  if (more.getBoundingClientRect().top <= window.innerHeight + buffer) loadWallPage();
}

async function loadWallPage() {
  if (!wallState || wallState.loading || wallState.failed || wallState.done) return;
  wallState.loading = true;
  const gen = wallGen;
  const { view, offset, pending, libraryID, entity, search, status, favorite, sort, order } = wallState;
  const compactFirstPage = offset === 0 && view === 'movies' && !pending && !libraryID && !entity &&
    !search && !status && !favorite && sort === 'datecreated' && order === 'desc';
  const more = document.querySelector('#wall-more');
  if (more) more.textContent = '加载中…';
  try {
    let data;
    if (pending) {
      const query = new URLSearchParams({ status: pending, search, sort, order, limit: WALL_PAGE_SIZE, offset });
      if (libraryID) query.set('library_id', libraryID);
      if (entity) query.set(entity[0], entity[2]);
      data = await api('/items?' + query);
    } else {
      const query = wallEmbyQuery(wallState, compactFirstPage ? 24 : WALL_PAGE_SIZE);
      const result = await embyRequest(embyUserPath() + '/Items?' + query.toString());
      data = { items: result.Items, total: result.TotalRecordCount };
    }
    if (!wallState || wallGen !== gen) return; // 已被新的搜索/筛选作废，丢弃过期响应
    wallState.total = data.total;
    const items = data.items || [];
    if (wallState.pending === 'index_recovery') {
      for (const item of items) item.maintenance = 'index_recovery';
    }
    wallState.items.push(...items);
    wallState.offset += items.length;
    wallState.done = items.length === 0 || wallState.offset >= data.total;
    if (items.length) {
      document.querySelector('#wall').insertAdjacentHTML('beforeend',
        items.map(item => wallCard(item, wallState.layout)).join(''));
    }
    const count = document.querySelector('#wall-count');
    const scope = [
      wallState.libraryName,
      wallState.collection ? `合集：${wallState.collection.Name || ''}` : '',
      !wallState.collection && wallState.entity ? `${wallState.entity[1]}：${wallState.entity[2]}` : '',
      wallState.status ? (WALL_STATUS_TEXT[wallState.status] || wallState.status) : ''
    ].filter(Boolean).join(' · ');
    if (count) count.textContent = `共 ${data.total} 条${scope ? ' · ' + scope : ''} · 已加载 ${wallState.items.length}`;
    const emptyBox = document.querySelector('#wall-empty');
    if (emptyBox) {
      const what = wallState.collection ? (wallState.collection.Name ? `「${wallState.collection.Name}」的影片` : '合集影片')
        : wallState.entity ? `「${wallState.entity[2]}」的影片`
        : wallState.view === 'collections' ? '合集'
        : (wallState.libraryName ? `「${wallState.libraryName}」的影片` : '影片');
      emptyBox.innerHTML = data.total === 0
        ? empty(wallState.pending ? '没有未刮削或需处理的影片' : wallState.status ? `没有 ${WALL_STATUS_TEXT[wallState.status] || wallState.status} 的${what}` : `没有符合条件的${what}`,
            wallState.search ? '试试其它关键词。' : (wallState.view === 'collections' && !wallState.collection ? '还没有自动合集，至少需要 2 部同系列影片。' : '添加媒体库并扫描后再来看看。'))
        : '';
    }
    if (more) more.textContent = wallState.done && data.total > 0 ? `已全部加载（共 ${data.total} 条）` : '';
  } catch (error) {
    if (!wallState || wallGen !== gen) return;
    wallState.failed = true;
    if (more) {
      more.innerHTML = `<span role="alert">加载失败：${esc(error.message || error)}</span> <button class="btn btn-sm" type="button" id="wall-retry">重试</button>`;
      more.querySelector('#wall-retry').addEventListener('click', () => {
        if (!wallState || wallGen !== gen) return;
        wallState.failed = false;
        loadWallPage();
      });
    }
  } finally {
    if (wallState && wallGen === gen) {
      wallState.loading = false;
      // 轻量首批只在未填满视口时续载，避免预取距离抵消首批缩减。
      wallMaybeLoadMore(compactFirstPage ? 0 : undefined);
    }
  }
}

// 切换布局只重绘已加载的卡片：Emby 的布局菜单是纯前端切换，不该为一个视图偏好重发列表请求。
function repaintWall() {
  const wall = document.querySelector('#wall');
  if (!wall || !wallState) return;
  wall.className = 'wall wall-layout-' + wallState.layout + (wallState.layout === 'list' ? ' wall-list' : '');
  wall.innerHTML = wallState.items.map(item => wallCard(item, wallState.layout)).join('');
}

/* ------------------------------------------------------------ 详情抽屉 */
// 实体筛选参数：抽屉里点演员/类型/厂商/合集/标签会带着其中一个参数回到媒体墙。
// 必须与后端 SearchAdmin 认识的查询参数逐一对应（admin.go 解析
// tag/genre/studio/person/collection）；少一个，那类链接点了就等于没筛，
// URL 里还会留下一个清不掉的参数。
const ENTITY_PARAMS = [['person', '演员'], ['genre', '类型'], ['studio', '厂商'], ['collection', '合集'], ['tag', '标签']];

const detailOverlay = document.querySelector('#detail-overlay');
const detailDrawer = document.querySelector('#detail-drawer');

let detailGen = 0;
let detailStills = [];
let detailStillsId = null;
let stillsIndex = 0;
let stillsTrigger = null;
let detailTranslationStop = null;
let detailArtworkStop = null;
let detailSpritesStop = null;

function closeDetail() {
  if (detailStills.length) closeStills();
  detailStills = []; detailStillsId = null;
  if (typeof detailTranslationStop !== 'undefined') { detailTranslationStop?.(); detailTranslationStop = null; }
  if (typeof detailArtworkStop !== 'undefined') { detailArtworkStop?.(); detailArtworkStop = null; }
  if (typeof detailSpritesStop !== 'undefined') { detailSpritesStop?.(); detailSpritesStop = null; }
  detailGen += 1;
  detailDrawer.innerHTML = '';
  overlayPop('#detail-overlay');
}

// 剧照浮层：在详情抽屉之上叠一层大图；←/→ 翻页，Esc 逐层关闭。
// 数据来自 /api/admin/items/:id/detail 的 backdrops（主背景 + extrafanart 连续下标）。
function stillsURL(still) {
  return `/emby/Items/${esc(detailStillsId)}/Images/Backdrop/${still.index}?maxWidth=1600${still.tag ? '&tag=' + esc(still.tag) : ''}`;
}

function showStill(index) {
  if (!detailStills.length) return;
  stillsIndex = Math.max(0, Math.min(detailStills.length - 1, index));
  const image = document.querySelector('#stills-image');
  image.src = stillsURL(detailStills[stillsIndex]);
  image.alt = `剧照 ${stillsIndex + 1}/${detailStills.length}`;
  document.querySelector('#stills-counter').textContent = `${stillsIndex + 1} / ${detailStills.length}`;
  document.querySelector('#stills-prev').disabled = stillsIndex === 0;
  document.querySelector('#stills-next').disabled = stillsIndex === detailStills.length - 1;
}

let stillsOverlayBound = false;

// 浮层事件只在第一次打开时绑定一次；绑定集中在这里，boot 不需要额外 DOM 契约。
function bindStillsOverlay() {
  if (stillsOverlayBound) return;
  stillsOverlayBound = true;
  const overlay = document.querySelector('#stills-overlay');
  document.querySelector('#stills-close').addEventListener('click', closeStills);
  document.querySelector('#stills-prev').addEventListener('click', () => showStill(stillsIndex - 1));
  document.querySelector('#stills-next').addEventListener('click', () => showStill(stillsIndex + 1));
  overlay.addEventListener('click', event => { if (event.target.id === 'stills-overlay') closeStills(); });
  overlay.addEventListener('keydown', event => {
    if (event.key === 'ArrowLeft') { event.preventDefault(); showStill(stillsIndex - 1); }
    else if (event.key === 'ArrowRight') { event.preventDefault(); showStill(stillsIndex + 1); }
  });
  // 原生 Esc 关闭不经过 closeStills，这里补一次栈同步与焦点归还。
  overlay.addEventListener('close', () => {
    const index = openOverlays.indexOf('#stills-overlay');
    if (index !== -1) openOverlays.splice(index, 1);
    const trigger = stillsTrigger;
    stillsTrigger = null;
    if (trigger && typeof trigger.focus === 'function' && document.contains(trigger)) trigger.focus();
  });
}

function openStills(index, trigger) {
  bindStillsOverlay();
  stillsTrigger = trigger || null;
  showStill(index);
  overlayPush('#stills-overlay');
}

function closeStills() {
  const trigger = stillsTrigger;
  stillsTrigger = null;
  overlayPop('#stills-overlay');
  if (trigger && typeof trigger.focus === 'function' && document.contains(trigger)) trigger.focus();
}

// gotoEntity 跳到媒体墙并按该实体过滤（单值筛选，URL 可见、抽屉关闭）。
function gotoEntity(key, value) {
  const qs = new URLSearchParams();
  ENTITY_PARAMS.forEach(([k]) => qs.delete(k));
  qs.set(key, value);
  // 合集和媒体库都使用 ParentId；合集跳转明确切到全部媒体库，不伪造交集。
  if (key !== 'collection' && wallState && wallState.libraryID) qs.set('library_id', wallState.libraryID);
  history.pushState({}, '', location.pathname + '?' + qs.toString() + '#items');
  closeDetail();
  pageItems();
}

const fmtSize = bytes => {
  if (!bytes) return '—';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let value = bytes, unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit += 1; }
  return `${value.toFixed(value < 10 && unit > 0 ? 1 : 0)} ${units[unit]}`;
};

const fmtDuration = seconds => {
  if (!seconds) return '';
  const total = Math.round(seconds);
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  return h ? `${h} 小时 ${m} 分` : `${m} 分钟`;
};

// streamTable 把 Emby 的 MediaStream 数组渲染成表格（视频/音频/字幕分节）。
function streamTable(streams) {
  if (!streams || !streams.length) return '<p class="hint" style="margin:8px 0 0">未探测</p>';
  const rows = streams.map(s => {
    const type = { Video: '视频', Audio: '音频', Subtitle: '字幕' }[s.Type] || s.Type || '—';
    // primary 是判断「这条流是什么」的最小信息，extra 是码率/配置这类补充；窄屏默认只露 primary。
    const primary = s.Type === 'Video'
      ? [s.Codec && String(s.Codec).toUpperCase(), s.Width && s.Height ? `${s.Width}×${s.Height}` : '']
      : [s.Codec && String(s.Codec).toUpperCase(), s.ChannelLayout || (s.Channels ? `${s.Channels}ch` : '')];
    const extra = s.Type === 'Video'
      ? [s.BitRate ? `${Math.round(s.BitRate / 1000)} kbps` : '', s.Profile, s.BitDepth ? `${s.BitDepth}bit` : '']
      : [s.BitRate ? `${Math.round(s.BitRate / 1000)} kbps` : '', s.Language, s.SampleRate ? `${s.SampleRate} Hz` : ''];
    const head = primary.filter(Boolean).map(value => esc(value)).join(' · ');
    const rest = extra.filter(Boolean).map(value => esc(value)).join(' · ');
    return `<tr><td class="mono" data-label="序号">#${esc(s.Index ?? '')}</td><td data-label="类型">${esc(type)}</td>
      <td class="mono" data-label="参数">${head || '—'}${rest ? `<span class="stream-extra"> · ${rest}</span><button type="button" class="stream-more" data-stream-more aria-expanded="false">更多</button>` : ''}</td>
      <td class="mono" data-label="标记">${esc([s.IsDefault ? '默认' : '', s.IsForced ? '强制' : '', s.IsExternal ? '外挂' : ''].filter(Boolean).join(' ') || '—')}</td></tr>`;
  }).join('');
  return `<div class="table-wrap stream-table" tabindex="0" role="region" aria-label="媒体流信息"><table>
    <caption class="sr-only">媒体流信息</caption>
    <thead><tr><th scope="col">#</th><th scope="col">类型</th><th scope="col">参数</th><th scope="col">标记</th></tr></thead>
    <tbody>${rows}</tbody></table></div>`;
}

function detailMetaRow(label, value, key) {
  if (!value) return '';
  const body = Array.isArray(value)
    ? value.filter(Boolean).map(v => (key ? `<button class="entity-link" data-entity-key="${esc(key)}" data-entity-value="${esc(v)}">${esc(v)}</button>` : esc(v))).join(' ')
    : (key ? `<button class="entity-link" data-entity-key="${esc(key)}" data-entity-value="${esc(value)}">${esc(value)}</button>` : esc(value));
  return `<div class="detail-meta-row"><dt>${esc(label)}</dt><dd>${body}</dd></div>`;
}

const EDIT_LOCK_FIELDS = [['Name', '标题'], ['Number', '番号'], ['OriginalTitle', '原名'], ['Overview', '简介'], ['ProductionYear', '年份'], ['Genres', '类型'], ['Tags', '标签'], ['Studios', '制作商'], ['Maker', '厂商'], ['Label', '厂牌']];

function editLockFields(original, inputs) {
  const known = new Set(EDIT_LOCK_FIELDS.map(([name]) => name.toLowerCase()));
  return [...new Set([
    ...(original || []).filter(name => !known.has(name.toLowerCase())),
    ...Array.from(inputs).filter(input => input.checked).map(input => input.dataset.lockField)
  ])];
}

// Explicit R1 recovery: re-read current NFO, never submit the old edit body.
function renderEditRecovery(panel, id, result, onRecovered, isCurrent) {
  panel.hidden = false;
  const digest = result.recovery && result.recovery.nfo_sha256;
  panel.innerHTML = `<p role="alert">NFO 已保存，但索引未完成。${result.manual_status === 'pending' ? '手动录入标记也未保存，请暂停自动刮削。' : ''} 不要再次提交旧表单。</p>
    <p class="hint">恢复只重读当前 NFO，不覆盖文件。文件已变化时请重新打开条目核对；若无法恢复，请由管理员检查文件权限、媒体库及数据库后人工对账。此操作未排入后台队列。</p>
    ${digest ? '<button class="btn" type="button" data-recover-edit>重试当前 NFO 索引</button>' : ''}
    <p role="alert" data-recovery-error></p>`;
  const retry = panel.querySelector('[data-recover-edit]');
  if (!retry) return;
  retry.addEventListener('click', async () => {
    if (!isCurrent() || retry.disabled) return;
    retry.disabled = true;
    try {
      const next = await api(`/items/${id}/recover-edit`, { method: 'POST', body: JSON.stringify({ nfo_sha256: digest }) });
      if (!isCurrent()) return;
      if (next.status === 'partial_success') renderEditRecovery(panel, id, next, onRecovered, isCurrent);
      else onRecovered();
    } catch (error) {
      if (!isCurrent()) return;
      panel.querySelector('[data-recovery-error]').textContent = error.message;
      retry.disabled = false;
    }
  });
}

/* ------------------------------------------------------ 本地字幕标记整理 */
function bindSubtitleMarks(panel, toggle, movieId, isCurrent) {
  let preview = null, overwrite = false, busy = false, finished = false;
  const imageNote = '未重下载海报，旧图角标可能未同步';
  const close = () => {
    panel.hidden = true;
    toggle.disabled = false;
    toggle.setAttribute('aria-expanded', 'false');
    toggle.focus();
  };
  const render = (message = '') => {
    panel.setAttribute('aria-labelledby', 'subtitle-marks-title');
    panel.innerHTML = `<h3 id="subtitle-marks-title">本地字幕标记整理</h3>
      <p class="hint">仅整理当前主片的版本标签与程序归属，不抓取资料、不重下载图片，不需要 MetaTube 配置。</p>
      <label class="check"><input id="subtitle-marks-overwrite" type="checkbox"${overwrite ? ' checked' : ''}${busy ? ' disabled' : ''}> 覆盖已有程序标记（仍保留人工标签与字段锁）</label>
      <p class="hint">默认只补缺失；更改模式后必须重新预览。</p>
      <div id="subtitle-marks-preview" aria-live="polite">${message ? `<p role="${busy ? 'status' : 'alert'}">${esc(message)}</p>` : ''}
      ${preview ? `<dl class="detail-meta">
        ${detailMetaRow('影片', preview.title)}${detailMetaRow('媒体库', preview.library_name)}${detailMetaRow('当前主片', preview.main_file)}
        ${detailMetaRow('当前标签', preview.before.length ? preview.before : ['无'])}
        ${detailMetaRow('当前程序归属', preview.previous_owned.length ? preview.previous_owned : ['无（不追认人工同名标签）'])}
        ${detailMetaRow('拟提交归属', preview.owned.length ? preview.owned : ['无'])}
        ${detailMetaRow('拟新标签', preview.after.length ? preview.after : ['无'])}
        ${detailMetaRow('推断标记', preview.evidence.tag || '无')}${detailMetaRow('证据代码', preview.evidence.code)}
        ${detailMetaRow('推断来源', preview.evidence.source)}${detailMetaRow('匹配文件', preview.evidence.matches.length ? preview.evidence.matches : ['无'])}
      </dl><p>${preview.protected ? '受保护：字段锁或只补缺失规则使现有标签保持不变；覆盖模式也不会解除字段锁。' : preview.changed ? '将按以上预览整理标签，仅撤销程序拥有的旧标记。' : '无变化：当前标签无需整理。'}</p>` : ''}</div>
      <p class="hint">${esc(preview?.image_note || imageNote)}</p>
      <div class="detail-actions"><button id="subtitle-marks-preview-button" type="button" class="btn"${busy ? ' disabled' : ''}>重新预览</button>
      ${preview ? `<button id="subtitle-marks-confirm" type="button" class="btn btn-accent"${busy ? ' disabled' : ''}>确认整理${overwrite ? '（覆盖程序标记）' : '（只补缺失）'}</button>` : ''}
      <button id="subtitle-marks-close" type="button" class="btn"${busy ? ' disabled' : ''}>关闭</button></div>`;
    panel.setAttribute('aria-busy', String(busy));
    panel.querySelector('#subtitle-marks-overwrite').addEventListener('change', event => {
      if (busy || finished || !isCurrent()) return;
      overwrite = event.target.checked;
      void loadPreview();
    });
    panel.querySelector('#subtitle-marks-preview-button').addEventListener('click', loadPreview);
    panel.querySelector('#subtitle-marks-close').addEventListener('click', close);
    panel.querySelector('#subtitle-marks-confirm')?.addEventListener('click', confirm);
  };
  const loadPreview = async () => {
    if (busy || finished || !isCurrent()) return;
    preview = null;
    busy = true;
    render('正在只读预览本地文件…');
    let message = '';
    try {
      const result = await api(`/items/${movieId}/subtitle-marks/preview`, { method: 'POST', body: JSON.stringify({ overwrite }) });
      if (!isCurrent()) return;
      preview = result;
    } catch (error) {
      if (!isCurrent()) return;
      message = error.message;
    }
    busy = false;
    render(message);
    panel.querySelector(preview ? '#subtitle-marks-confirm' : '#subtitle-marks-preview-button').focus();
  };
  const confirm = async () => {
    if (busy || finished || !preview || !isCurrent()) return;
    const body = { overwrite, version: preview.version };
    busy = true;
    render('正在确认整理；关闭详情不会取消服务端写入。');
    try {
      const result = await api(`/items/${movieId}/subtitle-marks`, { method: 'POST', body: JSON.stringify(body) });
      if (!isCurrent()) return;
      finished = true;
      busy = false;
      preview = null;
      panel.setAttribute('aria-busy', 'false');
      panel.setAttribute('aria-labelledby', 'subtitle-marks-result-title');
      panel.innerHTML = `<section class="panel" role="status" aria-live="polite" aria-atomic="true" aria-labelledby="subtitle-marks-result-title">
        <h3 id="subtitle-marks-result-title">${result.status === 'partial_success' ? '整理有事项需核对' : result.status === 'unchanged' ? '无变化' : '字幕标记整理完成'}</h3>
        <p>${result.saved ? 'NFO 已保存。' : '本次未保存新的 NFO。'}不会自动重试写入。</p>
        <dl class="detail-meta">${detailMetaRow('标签保存', result.saved ? '已保存' : '未保存新内容')}${detailMetaRow('程序归属', result.ownership_saved ? '已保存' : '未保存')}${detailMetaRow('单片索引', result.indexed ? '已更新' : '未更新')}</dl>
        ${!result.ownership_saved || result.auto_marks_error ? `<h4>标记归属需人工核对</h4><p>请人工核对标签与归属记录，不要直接重新整理。重扫不能恢复归属记录。</p><p class="hint">${esc(result.auto_marks_error || '程序归属未保存')}</p>` : ''}
        ${!result.indexed || result.refresh_error ? `<h4>索引需重扫</h4><p>请核对后在媒体库中手动重扫；这不会恢复程序归属。</p><p class="hint">${esc(result.refresh_error || '单片索引未更新')}</p>` : ''}
        ${result.canceled ? '<p>请求已中止，请以上述真实保存范围为准。</p>' : ''}
        ${result.warnings.length ? `<h4>整理警告</h4><ul>${result.warnings.map(warning => `<li>${esc(warning)}</li>`).join('')}</ul>` : ''}
        <p class="hint">${esc(imageNote)}</p><button id="subtitle-marks-done" type="button" class="btn btn-accent">完成</button></section>`;
      panel.querySelector('#subtitle-marks-done').addEventListener('click', close);
      panel.querySelector('#subtitle-marks-done').focus();
    } catch (error) {
      if (!isCurrent()) return;
      preview = null; // A failed response is not evidence of zero writes; never replay this version.
      busy = false;
      render(error.status === 409
        ? `预览已失效，请重新预览并再次明确确认。${error.message}`
        : `${!error.status || error.status >= 500 ? '结果未知，先核对再重试。' : '确认未完成，请先核对保存状态，再重新预览。'}不能据 HTTP 失败判断零写入。${error.message}`);
      panel.querySelector('#subtitle-marks-preview-button').focus();
    }
  };
  toggle.addEventListener('click', () => {
    if (toggle.disabled || !isCurrent()) return;
    toggle.disabled = true;
    toggle.setAttribute('aria-expanded', 'true');
    panel.hidden = false;
    finished = false;
    overwrite = false;
    void loadPreview();
  });
}

/* 遮罩焦点：四个浮层都是原生 <dialog>，模态语义（焦点限制、Esc 关闭、背景隔离、
   滚动链）由浏览器承担；这里只维护开启顺序，供 toast 找到最上层反馈条与路由切换时收起。 */
const OVERLAY_LAYERS = ['#scrape-overlay', '#player-overlay', '#detail-overlay', '#stills-overlay', '#update-overlay'];
const openOverlays = [];

function overlayVisible(selector) {
  const overlay = document.querySelector(selector);
  return !!overlay && overlay.open === true;
}

function topOverlaySelector() {
  return openOverlays[openOverlays.length - 1] || '';
}

// 路由切换时按层级从上到下收起浮层，避免播放器/详情跨页残留。
function closeOverlaysForNavigation() {
  document.querySelector('#cover-preview-dialog[open]')?.close();
  if (overlayVisible('#update-overlay')) closeUpdateDialog();
  if (overlayVisible('#scrape-overlay')) closeScrapePreview();
  if (overlayVisible('#player-overlay')) closePlayer();
  if (overlayVisible('#stills-overlay')) closeStills();
  if (overlayVisible('#detail-overlay')) closeDetail();
}

function overlayFocusables(selector) {
  const overlay = document.querySelector(selector);
  if (!overlay || typeof overlay.querySelectorAll !== 'function') return [];
  return Array.from(overlay.querySelectorAll(
    'button:not([disabled]), summary, [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'
  )).filter(element => !element.hidden && (typeof element.getClientRects !== 'function' || element.getClientRects().length > 0));
}

function overlayContains(overlay, element) {
  if (!overlay || !element) return false;
  return typeof overlay.contains === 'function' ? overlay.contains(element) : false;
}

// overlayPush 以模态方式打开浮层并记录顺序；重复打开同一浮层不会重复入栈。
function overlayPush(selector) {
  const overlay = document.querySelector(selector);
  if (!overlay) return;
  if (typeof overlay.querySelector === 'function' && !overlay.querySelector('.overlay-feedback')) {
    const feedback = document.createElement('p'); feedback.className = 'overlay-feedback'; feedback.hidden = true;
    overlay.firstElementChild?.prepend(feedback);
  }
  if (typeof overlay.showModal === 'function' && !overlay.open) overlay.showModal();
  const index = openOverlays.indexOf(selector);
  if (index !== -1) openOverlays.splice(index, 1);
  openOverlays.push(selector);
  const target = overlayFocusables(selector)[0] || overlay;
  if (target && typeof target.focus === 'function') target.focus();
}

// overlayFocusFirst 在异步内容渲染后把焦点移到首个可操作元素；焦点已离开则不抢。
function overlayFocusFirst(selector) {
  if (topOverlaySelector() !== selector) return;
  const overlay = document.querySelector(selector);
  const active = document.activeElement;
  if (active && active !== document.body && active !== overlay && !overlayContains(overlay, active)) return;
  const target = overlayFocusables(selector)[0];
  if (target && typeof target.focus === 'function') target.focus();
}

// overlayPop 关闭浮层；焦点归还触发元素由 dialog.close() 负责。
function overlayPop(selector) {
  const index = openOverlays.indexOf(selector);
  if (index !== -1) openOverlays.splice(index, 1);
  const overlay = document.querySelector(selector);
  if (overlay && overlay.open && typeof overlay.close === 'function') overlay.close();
}
/* 遮罩焦点结束 */

async function openMaintenanceDetail(item, edit = false) {
  if (typeof detailTranslationStop !== 'undefined') { detailTranslationStop?.(); detailTranslationStop = null; }
  if (typeof detailArtworkStop !== 'undefined') { detailArtworkStop?.(); detailArtworkStop = null; }
  if (typeof detailSpritesStop !== 'undefined') { detailSpritesStop?.(); detailSpritesStop = null; }
  const gen = pageGen;
  const session = ++detailGen;
  const isCurrent = () => gen === pageGen && session === detailGen;
  const shell = body => `<div class="detail-toolbar"><button id="detail-close" class="icon-btn" aria-label="关闭详情 (Esc)"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><path d="m6 6 12 12M18 6 6 18"/></svg></button></div><p class="overlay-feedback" hidden></p><div id="detail-content">${body}</div>`;
  detailDrawer.innerHTML = shell('<div class="detail-body" role="status">加载中…</div>');
  document.querySelector('#detail-close').addEventListener('click', closeDetail);
  overlayPush('#detail-overlay');
  let data;
  try {
    data = await api(`/items/${item.id}/detail${edit === 'index_recovery' ? '?recovery=1' : ''}`);
  } catch (error) {
    if (!isCurrent()) return;
    document.querySelector('#detail-content').innerHTML = `<div class="detail-body"><p role="alert">${esc(error.message || error)}</p><button id="detail-retry" class="btn">重试加载</button></div>`;
    document.querySelector('#detail-retry').addEventListener('click', () => openMaintenanceDetail(item, edit));
    return;
  }
  if (!isCurrent()) return;
  // 注意：store.Movie 的 JSON 字段名大小写并不统一——只有少数几个字段带小写下划线 tag
  // （id / collection / official_rating / source_path / source_protocol / created_at …），
  // 其余保持 Go 字段名。取值时按接口实际返回的键来写。
  const m = data.movie || {};
  detailStills = Array.isArray(data.backdrops) ? data.backdrops : [];
  detailStillsId = m.id;
  const title = movieDisplayTitle(m) || String(item.id);
  const st = m.Status || '';
  const playable = st === 'success' || st === 'manual';
  // 详情海报渲染 104px 宽，背景铺满抽屉；按 1x/2x 取 120/240 与 540/1080，避免拉原图。
  const posterBase = m.PosterPath ? `/emby/Items/${m.id}/Images/Primary` : '';
  const poster = posterBase ? `${posterBase}?maxWidth=240` : '';
  const posterSrcset = posterBase ? `${posterBase}?maxWidth=120 1x, ${posterBase}?maxWidth=240 2x` : '';
  const backdropBase = m.BackdropPath ? `/emby/Items/${m.id}/Images/Backdrop`
    : (m.LandscapePath ? `/emby/Items/${m.id}/Images/Thumb` : posterBase);
  const backdrop = backdropBase ? `${backdropBase}?maxWidth=1080` : '';
  const backdropSrcset = backdropBase ? `${backdropBase}?maxWidth=540 1x, ${backdropBase}?maxWidth=1080 2x` : '';
  const head = [numberUnlessInTitle(title, cleanDisplayName(m.Number)), m.Year, fmtDuration(m.RuntimeSeconds), m.Rating ? `★ ${m.Rating}` : ''].filter(Boolean).join(' · ');
  const actors = data.actors || [];
  const lockedFields = data.locked_fields || [];
  const lockedNames = new Set(lockedFields.map(name => name.toLowerCase()));
  const metaTubeId = data.metatube_id;
  // 展示与复制都用官方格式：历史 metatube: 前缀去掉，后缀不丢；无法解析时原样作文本。
  const metaTubeIDText = metaTubeId.valid ? metaTubeId.canonical : metaTubeId.saved;

  document.querySelector('#detail-content').innerHTML = `
    <div class="detail-hero">
      ${backdrop ? `<img class="detail-backdrop" src="${esc(backdrop)}"${backdropSrcset ? ` srcset="${esc(backdropSrcset)}"` : ''} alt="">` : ''}
      <div class="detail-hero-body">
        ${poster ? `<img class="detail-poster" width="104" height="156" src="${esc(poster)}"${posterSrcset ? ` srcset="${esc(posterSrcset)}"` : ''} alt="">` : ''}
        <div class="detail-hero-text">
          <h2>${esc(title)}</h2>
          <p class="detail-sub">${esc(head || '—')}</p>
          <div class="detail-badges">${statusBadge(st)}${m.collection ? `<span class="badge manual">合集 ${esc(m.collection)}</span>` : ''}</div>
        </div>
      </div>
    </div>
    <div class="detail-body">
      <div class="detail-actions">
        ${playable
          ? `<button id="detail-play" class="btn btn-accent">${icon('play')}<span>播放</span></button>`
          : `<span class="hint" style="margin:0">该影片暂无可用源</span>`}
      </div>
      <details class="disclosure detail-maintenance"><summary class="disclosure-summary">维护与元数据编辑</summary><div class="disclosure-body">
      <div class="detail-actions">
        <button id="detail-probe" class="btn">${icon('probe')}<span>探测媒体信息</span></button>
        <button id="detail-scrape" class="btn">${icon('search')}<span>刮削</span></button>
        <button id="detail-reread" class="btn">${icon('refresh')}<span>重读源</span></button>
        <button id="detail-edit-toggle" class="btn" aria-expanded="false" aria-controls="detail-edit">${icon('edit')}<span>编辑元数据</span></button>
        ${typeof me !== 'undefined' && me?.is_admin ? `<button id="detail-subtitle-marks-toggle" type="button" class="btn" aria-expanded="false" aria-controls="detail-subtitle-marks">${icon('edit')}<span>字幕标记整理</span></button>` : ''}
      </div>
      ${typeof me !== 'undefined' && me?.is_admin ? '<section id="detail-subtitle-marks" class="detail-section subtitle-marks" aria-labelledby="subtitle-marks-title" hidden></section>' : ''}

      ${typeof me !== 'undefined' && me?.is_admin ? '<div id="detail-artwork"></div><div id="detail-sprites"></div>' : ''}
      ${typeof me !== 'undefined' && me?.is_admin ? `<section class="detail-section"><h3>仅翻译</h3>${translationWidget('detail-translate')}</section>` : ''}
      <section class="detail-section" id="detail-edit" hidden>
        <h3>编辑元数据 <small>写入 NFO，保存后归入「手动录入」</small></h3>
        <form id="detail-edit-form" class="field-grid" aria-describedby="edit-clear-hint">
          <p id="edit-clear-hint" class="hint" style="grid-column:1/-1">留空的文本、列表和年份会清除对应元数据；未展示的字段保持不变。取消不会保存。</p>
          <div class="field"><label for="e-title">标题</label><input id="e-title" value="${esc(m.Title || '')}"></div>
          <div class="field"><label for="e-number">番号</label><input id="e-number" value="${esc(m.Number || '')}"></div>
          <div class="field"><label for="e-year">年份</label><input id="e-year" type="number" min="1900" max="2100" value="${esc(m.Year || '')}"></div>
          <div class="field"><label for="e-original">原名</label><input id="e-original" value="${esc(m.OriginalTitle || '')}"></div>
          <div class="field full"><label for="e-plot">简介</label><textarea id="e-plot">${esc(m.Plot || '')}</textarea></div>
          <div class="field"><label for="e-genres">类型（逗号分隔）</label><input id="e-genres" value="${esc((m.Genres || []).join(', '))}"></div>
          <div class="field"><label for="e-tags">标签（逗号分隔）</label><input id="e-tags" value="${esc((m.Tags || []).join(', '))}"></div>
          <div class="field"><label for="e-studios">制作商（逗号分隔）</label><input id="e-studios" value="${esc((m.Studios || []).join(', '))}"></div>
          <div class="field"><label for="e-maker">厂商</label><input id="e-maker" value="${esc(m.Maker || '')}"></div>
          <div class="field"><label for="e-label">厂牌</label><input id="e-label" value="${esc(m.Label || '')}"></div>
          <div class="field full"><label>源地址（只读，换源请用「重读源」）</label>
            <input value="${esc(m.source_path || '')}" readonly></div>
          <div class="field full">
            <label class="check"><input id="e-lock-data" type="checkbox"${data.lock_data ? ' checked' : ''}> 锁定全部元数据</label>
            <p class="hint">锁定阻止自动刮削覆盖（包括强制覆盖），仍允许人工编辑。全锁优先于以下单字段设置。</p>
            <div class="field-grid">${EDIT_LOCK_FIELDS.map(([name, label]) => `<label class="check"><input type="checkbox" data-lock-field="${esc(name)}"${lockedNames.has(name.toLowerCase()) ? ' checked' : ''}> 锁定${esc(label)}</label>`).join('')}</div>
          </div>
          <div class="form-foot" style="grid-column:1/-1">
            <button id="detail-edit-save" class="btn btn-accent" type="submit">${icon('plus')}<span>保存</span></button>
            <button id="detail-edit-cancel" class="btn" type="button">取消</button>
            <span class="hint" style="margin:0">走标签级更新，NFO 里未建模的标签不会被丢弃。</span>
          </div>
        </form>
        <div id="detail-edit-recovery" class="field full" hidden></div>
      </section>

      </div></details>

      ${m.Plot ? `<section class="detail-section"><h3>简介</h3><p class="detail-plot">${esc(m.Plot)}</p></section>` : ''}

      <section class="detail-section"><h3>元数据</h3>
        <dl class="detail-meta">
          ${detailMetaRow('番号', cleanDisplayName(m.Number))}
          ${detailMetaRow('原名', cleanDisplayName(m.OriginalTitle))}
          ${detailMetaRow('年份', m.Year ? String(m.Year) : '')}
          ${detailMetaRow('分级', m.official_rating)}
          ${detailMetaRow('类型', m.Genres, 'genre')}
          ${detailMetaRow('标签', m.Tags, 'tag')}
          ${detailMetaRow('厂商', m.Studios && m.Studios.length ? m.Studios : (m.Maker || m.Label), 'studio')}
          ${detailMetaRow('导演', m.Director)}
          ${detailMetaRow('合集', m.collection, 'collection')}
          ${detailMetaRow('媒体库', data.library_name)}
          ${detailMetaRow('来源', m.source_protocol ? String(m.source_protocol).toUpperCase() : '')}
          <div class="detail-meta-row"><dt>MetaTube ID</dt><dd>${metaTubeIDText
            ? `<code>${esc(metaTubeIDText)}</code> <button id="detail-metatube-copy" type="button" class="btn btn-sm">复制</button>${metaTubeId.valid ? '' : ' <span class="hint">已存值无法解析，不能精准复用；可在刮削弹窗手动填写</span>'}`
            : '<span class="hint">未设置</span>'}</dd></div>
        </dl>
      </section>

      <section class="detail-section"><h3>演员 <small>${actors.length}</small></h3>
        ${actors.length ? `<div class="avatar-grid">${actors.map(actor => `
          <button class="avatar-card" data-entity-key="person" data-entity-value="${esc(actor.name)}">
            ${actor.has_image
              ? `<img loading="lazy" src="/emby/Items/${esc(entityIdOf('person', actor.name))}/Images/Primary?maxWidth=200${actor.image_tag ? '&tag=' + esc(actor.image_tag) : ''}" alt="">`
              : `<span class="avatar-fallback">${esc((actor.name || '?').trim().slice(0, 1))}</span>`}
            <small>${esc(actor.name)}</small>
          </button>`).join('')}</div>`
          : '<p class="hint" style="margin:8px 0 0">NFO 中没有演员信息。</p>'}
      </section>

      <section class="detail-section"><h3>媒体信息 <small>${(data.files || []).length} 个文件</small></h3>
        ${(data.files || []).map(file => `
          <div class="detail-file">
            <div class="detail-file-head">
              <strong>${file.role === 'main' ? '主文件' : `分段 ${file.index - 1}`}</strong>
              <span class="mono">${esc(file.name)}</span>
              <span class="hint" style="margin:0">${esc(fmtSize(file.size))}</span>
              ${file.source_changed ? '<span class="badge pending">源已变更，媒体信息已失效</span><button type="button" class="btn btn-sm" data-reprobe>重新探测影片</button>' : file.probed ? '' : '<span class="badge pending">未探测</span>'}
            </div>
            ${streamTable(file.streams)}
            <p class="detail-path mono">${esc(file.path)}</p>
          </div>`).join('')}
      </section>

      ${detailStills.length ? `<section class="detail-section"><h3>剧照 <small>${detailStills.length} 张</small></h3>
        <div class="detail-stills">${detailStills.map((still, index) => `
          <button type="button" class="still-thumb" data-still-index="${index}" aria-label="查看第 ${index + 1} 张剧照">
            <img loading="lazy" src="/emby/Items/${esc(m.id)}/Images/Backdrop/${still.index}?maxWidth=320${still.tag ? '&tag=' + esc(still.tag) : ''}" alt="">
          </button>`).join('')}</div>
      </section>` : ''}

      <section class="detail-section"><h3>文件与时间</h3>
        <dl class="detail-meta">
          ${detailMetaRow('源文件', m.source_path)}
          ${detailMetaRow('NFO', m.NFOPath)}
          ${detailMetaRow('最后修改', fmtTime(data.modified_at))}
          ${detailMetaRow('入库时间', fmtTime(m.created_at))}
          ${detailMetaRow('上次刮削', fmtTime(m.last_scrape_at))}
          ${detailMetaRow('刮削结果', m.last_scrape_error)}
        </dl>
      </section>
    </div>`;

  document.querySelectorAll('.still-thumb').forEach(button => {
    button.addEventListener('click', () => openStills(Number(button.dataset.stillIndex), button));
  });
  const playBtn = document.querySelector('#detail-play');
  if (playBtn) playBtn.addEventListener('click', () => { closeDetail(); openPlayer(item); });
  const detailProbe = document.querySelector('#detail-probe');
  detailProbe.addEventListener('click', async () => {
    await probeItem(m.id);
    if (isCurrent()) openMaintenanceDetail(item);
  });
  detailDrawer.querySelectorAll('[data-reprobe]').forEach(button => button.addEventListener('click', () => detailProbe.click()));
  const artworkRoot = document.querySelector('#detail-artwork');
  if (artworkRoot && me?.is_admin) {
    if (typeof mountArtwork === 'function') {
      const identity = token, originalWall = wallGen;
      detailArtworkStop = mountArtwork(artworkRoot, {
        apiRequest: api, movie: m, identity,
        imageRequest: async (path, { signal }) => {
          if (token !== identity || localStorage.getItem('emby_token') !== identity) throw new Error('登录状态已改变');
          const response = await fetch(path, { signal, headers: { 'X-Emby-Token': identity } });
          if (!response.ok) throw new Error('封面预览不可用');
          return response.blob();
        },
        isCurrent: () => isCurrent() && token === identity && localStorage.getItem('emby_token') === identity && document.querySelector('#detail-artwork') === artworkRoot,
        onComplete: status => {
          if (!isCurrent() || token !== identity || localStorage.getItem('emby_token') !== identity) return;
          if (wallGen === originalWall) reloadWall();
          if (document.querySelector('#detail-edit')?.hidden !== false) openMaintenanceDetail(item);
          else toast('封面已更新；元数据编辑草稿保持，退出编辑后重新打开详情核对');
          if (status.index_refresh_failed) toast('封面文件已写入，但索引刷新失败；请核对封面，默认补缺可重试修复索引。', 'error');
          else if (status.failed || status.error) toast('封面任务已结束，但存在失败；请检查源文件和服务配置。', 'error');
        }
      });
    } else artworkRoot.innerHTML = '<p class="hint" role="status">封面维护资源未加载，请刷新页面重试。</p>';
  }
  const spritesRoot = document.querySelector('#detail-sprites');
  if (spritesRoot && me?.is_admin) {
    const identity = token;
    if (typeof mountSprites === 'function') {
      detailSpritesStop = mountSprites(spritesRoot, {
        apiRequest: api, movie: m, identity,
        isCurrent: () => isCurrent() && token === identity && localStorage.getItem('emby_token') === identity && document.querySelector('#detail-sprites') === spritesRoot,
        onComplete: () => { if (isCurrent() && token === identity) toast('视频预览已生成，重新打开播放器可使用最新时间轴预览；封面与元数据保持不变'); }
      });
    } else spritesRoot.innerHTML = '<p class="hint" role="status">视频预览资源未加载，请刷新页面重试。</p>';
  }
  const translateRoot = document.querySelector('#detail-translate');
  if (translateRoot && me?.is_admin) {
    const originalWall = wallGen;
    detailTranslationStop?.();
    detailTranslationStop = mountTranslation(translateRoot, () => ({ movie_ids: [m.id] }),
      () => isCurrent() && document.querySelector('#detail-translate') === translateRoot,
      () => {
        if (!isCurrent()) return;
        if (wallGen === originalWall) reloadWall();
        if (document.querySelector('#detail-edit')?.hidden !== false) openMaintenanceDetail(item);
        else toast('翻译已完成；当前编辑草稿保持，请退出编辑后重新打开详情核对');
      });
  }
  // 单条刮削走「预览 → 人工确认」，取消则零写入零请求（需求 5j）。
  const copyMetaTube = document.querySelector('#detail-metatube-copy');
  if (copyMetaTube) copyMetaTube.addEventListener('click', async () => {
    try { await navigator.clipboard.writeText(metaTubeIDText); toast('MetaTube ID 已复制', 'ok'); }
    catch { toast('复制失败，请手动选择', 'error'); }
  });
  if (typeof me !== 'undefined' && me?.is_admin) {
    bindSubtitleMarks(document.querySelector('#detail-subtitle-marks'), document.querySelector('#detail-subtitle-marks-toggle'), m.id, isCurrent);
  }
  document.querySelector('#detail-scrape').addEventListener('click', () => openScrapePreview(m, metaTubeId));
  document.querySelector('#detail-reread').addEventListener('click', async () => {
    try {
      const r = await api(`/items/${m.id}/reread`, { method: 'POST' });
      toast(`状态已更新：${STATUS_TEXT[r.status] || r.status}`);
      if (!isCurrent()) return;
      closeDetail();
      refreshPage(pageItems, gen);
    } catch (e) { toast(e.message, 'error'); }
  });
  // 元数据编辑：默认收起，点「编辑元数据」展开（表单已随抽屉渲染，取值即可）。
  const editSection = document.querySelector('#detail-edit');
  const editToggle = document.querySelector('#detail-edit-toggle');
  if (editToggle && editSection) {
    editToggle.addEventListener('click', () => {
      editSection.hidden = !editSection.hidden;
      editToggle.setAttribute('aria-expanded', String(!editSection.hidden));
    });
    if (edit === true || edit === 'unscraped') {
      editToggle.closest('details').open = true;
      editToggle.click();
    }
  }
  const editCancel = document.querySelector('#detail-edit-cancel');
  if (editCancel) editCancel.addEventListener('click', () => {
    editSection.hidden = true;
    editToggle?.setAttribute('aria-expanded', 'false');
  });
  const editForm = document.querySelector('#detail-edit-form');
  let editNeedsRecovery = false;
  if (editForm) editForm.addEventListener('submit', async event => {
    event.preventDefault();
    if (editNeedsRecovery) return; // Do not replay a stale edit after NFO was saved.
    const split = id => document.querySelector(id).value.split(/[,，]/).map(s => s.trim()).filter(Boolean);
    const year = Number(document.querySelector('#e-year').value) || 0;
    // 新人工 PATCH：空字符串/空数组/年份0是显式清除，false是显式解锁。
    // 不回退旧 PUT，否则清空会静默变成不修改。
    const body = {
      title: document.querySelector('#e-title').value.trim(),
      number: document.querySelector('#e-number').value.trim(),
      original_title: document.querySelector('#e-original').value.trim(),
      plot: document.querySelector('#e-plot').value,
      year,
      genres: split('#e-genres'),
      tags: split('#e-tags'),
      studios: split('#e-studios'),
      maker: document.querySelector('#e-maker').value.trim(),
      label: document.querySelector('#e-label').value.trim(),
      locked_fields: editLockFields(lockedFields, editForm.querySelectorAll('[data-lock-field]')),
      lock_data: document.querySelector('#e-lock-data').checked
    };
    const saveBtn = document.querySelector('#detail-edit-save');
    saveBtn.disabled = true;
    try {
      const result = await api(`/items/${m.id}`, { method: 'PATCH', body: JSON.stringify(body) });
      if (result.status === 'partial_success') {
        editNeedsRecovery = true;
        toast('NFO 已保存，索引尚未完成，请处理恢复提示', 'error');
        if (isCurrent()) renderEditRecovery(document.querySelector('#detail-edit-recovery'), m.id, result, () => {
          toast('索引恢复完成（手动录入）');
          closeDetail();
          refreshPage(pageItems, gen);
        }, isCurrent);
        return;
      }
      toast('元数据已保存（归类为手动录入）');
      if (!isCurrent()) return;
      closeDetail();
      refreshPage(pageItems, gen);
    } catch (e) {
      toast(e.message, 'error');
      saveBtn.disabled = false;
    }
  });
  // 媒体流补充参数：窄屏默认收起，逐条「更多/收起」展开，宽屏由 CSS 直接显示。
  detailDrawer.querySelectorAll('[data-stream-more]').forEach(btn => btn.addEventListener('click', () => {
    const row = btn.closest('tr');
    const expanded = !row.classList.contains('is-expanded');
    row.classList.toggle('is-expanded', expanded);
    btn.setAttribute('aria-expanded', String(expanded));
    btn.textContent = expanded ? '收起' : '更多';
  }));
  // 实体跳转：统一委托，演员卡片与元数据里的类型/标签/厂商/合集共用一条路径。
  detailDrawer.querySelectorAll('[data-entity-key]').forEach(el => el.addEventListener('click', () => {
    gotoEntity(el.dataset.entityKey, el.dataset.entityValue);
  }));
  overlayFocusFirst('#detail-overlay');
  if (edit === 'needs_attention') void openScrapePreview(m, metaTubeId);
  if (edit === 'index_recovery') {
    const panel = document.querySelector('#detail-edit-recovery');
    editToggle.closest('details').open = true;
    editSection.hidden = false;
    editToggle.setAttribute('aria-expanded', 'true');
    renderEditRecovery(panel, m.id, data, () => {
      toast('索引恢复完成（手动录入）');
      closeDetail();
      refreshPage(pageItems, gen);
    }, isCurrent);
    // Recovery is not an edit; keep the old indexed fields out of the write path.
    editForm.hidden = true;
    panel.querySelector('[data-recover-edit]')?.focus();
  }
}

// entityIdOf 生成与后端一致的虚拟实体 id（小写类型 + base64url 名称）。
function entityIdOf(kind, name) {
  const bytes = new TextEncoder().encode(name);
  let binary = '';
  bytes.forEach(byte => { binary += String.fromCharCode(byte); });
  return `${kind}:${btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')}`;
}

/* ---------------------------------------------------------------- 在线播放 */
let artInstance = null;
let spritePreviewStop = null;
let playbackStop = null;
let playerGen = 0;
// 关闭播放器后的回调（详情页用它刷新用户状态）；closePlayer 是唯一出口，所以在此处统一清空。
let playerOnClosed = null;

function closePlayer() {
  playerGen += 1;
  playbackStop?.(); playbackStop = null;
  spritePreviewStop?.(); spritePreviewStop = null;
  if (artInstance) { artInstance.destroy(); artInstance = null; }
  overlayPop('#player-overlay');
  const onClosed = playerOnClosed; playerOnClosed = null;
  onClosed?.();
}

// Video elements cannot send authentication headers; Emby stream URLs carry api_key.
function streamURL(id, kind) {
  return '/emby/Videos/' + encodeURIComponent(id) + '/' + kind + '?api_key=' + encodeURIComponent(token || '');
}

async function openPlayer(item, options = {}) {
  closePlayer();
  const session = ++playerGen, identity = token;
  playerOnClosed = typeof options.onClosed === 'function' ? options.onClosed : null;
  const current = () => session === playerGen && token === identity && localStorage.getItem('emby_token') === identity;
  const id = String(item.Id || item.id);
  const overlay = document.querySelector('#player-overlay');
  const title = movieDisplayTitle(item) || '播放';
  document.querySelector('#player-title').textContent = title;
  overlayPush('#player-overlay');
  const stage = document.querySelector('#player-stage');
  stage.innerHTML = '<p role="status">正在获取播放信息…</p>';
  try {
    const info = await embyRequest('/Items/' + encodeURIComponent(id) + '/PlaybackInfo', { method: 'POST', body: JSON.stringify({ UserId: String(me.id) }) });
    if (!current()) return;
    const source = info.MediaSources?.[0];
    if (!source?.DirectStreamUrl) throw new Error('该影片暂无可用播放源');
    const url = source.DirectStreamUrl.startsWith('/emby/') ? source.DirectStreamUrl : '/emby' + source.DirectStreamUrl;
    stage.innerHTML = '';
    const instance = artInstance = new Artplayer({
      container: stage, url, type: String(source.Container || '').toLowerCase() === 'webm' ? 'webm' : 'mp4',
      title, autoplay: true, volume: 1, playbackRate: true, aspectRatio: true,
      fullscreen: true, fullscreenWeb: true, setting: true, hotkey: true, pip: true, theme: '#e0a44b', lang: 'zh-cn'
    });
    let started = false, stopped = false, lastProgress = 0, queue = Promise.resolve();
    const report = (kind, eventName) => {
      const body = { ItemId: id, MediaSourceId: source.Id, PlaySessionId: info.PlaySessionId,
        PositionTicks: Math.max(0, Math.round((instance.currentTime || 0) * 10000000)), IsPaused: !instance.playing, EventName: eventName };
      // Preserve start/progress/stop order, including close while start is still in flight.
      queue = queue.then(() => {
        if (token !== identity || localStorage.getItem('emby_token') !== identity) return;
        return embyRequest('/Sessions/Playing' + (kind ? '/' + kind : ''), { method: 'POST', body: JSON.stringify(body), keepalive: kind === 'Stopped' });
      }).catch(error => { if (current()) toast('播放状态上报失败：' + error.message, 'error'); });
    };
    const stop = () => {
      if (stopped) return;
      stopped = true;
      if (started) report('Stopped', 'Stop');
    };
    playbackStop = stop;
    // 起点由调用方决定（详情页按「继续播放/从头播放」传入），未指定时沿用已有进度。
    const startTicks = Number(options.startTicks ?? item.UserData?.PlaybackPositionTicks ?? 0) || 0;
    instance.on('video:loadedmetadata', () => {
      const position = startTicks / 10000000;
      if (position > 0 && position < instance.duration) instance.seek = position;
    });
    instance.on('video:playing', () => {
      if (stopped) {
        // 自然结束后的重播需要新的 PlaySessionId；不能复用已停止的会话。
        if (current()) void openPlayer({ ...item, UserData: { ...item.UserData, PlaybackPositionTicks: 0 } });
        return;
      }
      if (!started) { started = true; report('', 'Start'); }
      else report('Progress', 'Unpause');
      lastProgress = Date.now();
    });
    instance.on('video:timeupdate', () => {
      if (started && !stopped && Date.now() - lastProgress >= 10000) { lastProgress = Date.now(); report('Progress', 'TimeUpdate'); }
    });
    instance.on('video:pause', () => { if (started && !stopped) report('Progress', 'Pause'); });
    instance.on('video:seeked', () => { if (started && !stopped) report('Progress', 'TimeUpdate'); });
    instance.on('video:ended', stop);
    instance.on('error', () => { if (current()) toast('播放失败：浏览器可能不支持该编码（如 H.265/MKV）', 'error'); });
    spritePreviewStop = mountEmbyPreview(instance, id, stage, identity, () => current() && artInstance === instance);
  } catch (error) {
    if (current()) stage.innerHTML = `<p role="alert">${esc(error.message)}</p>`;
  }
}

/* ---------------------------------------------------------------- 设置 */
// 防火墙页 = IP 黑名单 + 登录记录 + 播放记录（只读审计，管理员可见）。
// 黑名单块仍由 security.js 的 mountIPBlocklist 渲染，登录/播放两块在这里分页与合并。
const FIREWALL_PAGE_SIZE = 20;
let firewallFilters = { ip: '', result: 'all' };
let firewallLoginPage = 0, firewallPlayPage = 0;
let firewallRender = 0;

const playbackKindText = kind => ({ start: '开始播放', playing: '播放中', progress: '播放进度', stopped: '停止播放' }[kind] || kind || '—');
// position_ticks 是 Emby 的 100 纳秒刻度，10,000,000 ticks = 1 秒。没有总时长就不算百分比。
const ticksToClock = ticks => {
  const seconds = Math.floor(Math.max(0, Number(ticks) || 0) / 10000000);
  if (!seconds) return '—';
  const pad = value => String(value).padStart(2, '0');
  return `${pad(Math.floor(seconds / 3600))}:${pad(Math.floor(seconds / 60) % 60)}:${pad(seconds % 60)}`;
};
function firewallPager(id, page, total) {
  const pages = Math.max(1, Math.ceil(total / FIREWALL_PAGE_SIZE));
  return `<div class="pager" data-pager="${id}"><button type="button" class="btn btn-sm" data-page-step="-1"${page <= 0 ? ' disabled' : ''}>上一页</button><span class="hint" style="margin:0">第 ${page + 1} / ${pages} 页 · 共 ${total} 条</span><button type="button" class="btn btn-sm" data-page-step="1"${page + 1 >= pages ? ' disabled' : ''}>下一页</button></div>`;
}

async function pageFirewall() {
  const gen = pageGen, identity = token, render = ++firewallRender;
  const current = () => gen === pageGen && render === firewallRender && identity === token && localStorage.getItem('emby_token') === identity;
  stopSecurity();
  if (!me || !me.is_admin) {
    content.innerHTML = `<section class="panel">${empty('仅管理员可用', '防火墙只对管理员开放。')}</section>`;
    return;
  }
  content.innerHTML = `
    <div class="firewall-tabs" role="tablist" aria-label="防火墙分区">
      <button type="button" role="tab" id="firewall-tab-blocklist" aria-controls="firewall-panel-blocklist" aria-selected="true" tabindex="0">IP 黑名单</button>
      <button type="button" role="tab" id="firewall-tab-login" aria-controls="firewall-panel-login" aria-selected="false" tabindex="-1">登录记录</button>
      <button type="button" role="tab" id="firewall-tab-play" aria-controls="firewall-panel-play" aria-selected="false" tabindex="-1">播放记录</button>
    </div>
    <div id="firewall-panel-blocklist" class="firewall-panel" role="tabpanel" aria-labelledby="firewall-tab-blocklist" tabindex="0">
      <div id="firewall-blocklist"></div>
    </div>
    <div id="firewall-panel-login" class="firewall-panel" role="tabpanel" aria-labelledby="firewall-tab-login" tabindex="0" hidden>
      <section class="panel firewall-audit" aria-labelledby="firewall-login-title">
        <div class="panel-head"><h2 id="firewall-login-title">登录记录</h2><span class="hint" style="margin:0">只读 · 保留 90 天且最多 5 万条</span><button id="firewall-login-refresh" class="btn btn-sm" type="button">${icon('refresh')} 刷新</button></div>
        <form id="firewall-login-filter" class="field-grid audit-filter">
          <div class="field"><label for="firewall-login-ip">来源 IP（精确匹配）</label><input id="firewall-login-ip" type="text" inputmode="text" autocomplete="off" placeholder="IPv4 或 IPv6；留空为全部" value="${esc(firewallFilters.ip)}"></div>
          <div class="field"><label for="firewall-login-result">登录结果</label><select id="firewall-login-result">${[['all', '全部结果'], ['success', '成功'], ['failed', '失败']].map(([value, text]) => `<option value="${value}"${firewallFilters.result === value ? ' selected' : ''}>${text}</option>`).join('')}</select></div>
          <div class="form-foot"><button class="btn" type="submit">应用筛选</button><button class="btn" id="firewall-login-reset" type="button">清除筛选</button></div>
        </form>
        <p class="hint">IP 为精确匹配，不支持模糊查询或 CIDR；筛选与翻页同时生效，每页 ${FIREWALL_PAGE_SIZE} 条。</p>
        <p id="firewall-login-error" role="alert" hidden></p>
        <div id="firewall-login-body"></div>
      </section>
    </div>
    <div id="firewall-panel-play" class="firewall-panel" role="tabpanel" aria-labelledby="firewall-tab-play" tabindex="0" hidden>
      <section class="panel firewall-audit" aria-labelledby="firewall-play-title">
        <div class="panel-head"><div><h2 id="firewall-play-title">播放记录</h2><p class="hint">按账户和影片合并 · 保留 90 天</p></div><button id="firewall-play-refresh" class="btn btn-sm" type="button">${icon('refresh')} 刷新</button></div>
        <p id="firewall-play-error" role="alert" hidden></p>
        <div id="firewall-play-body"><p class="hint">正在读取播放记录…</p></div>
      </section>
    </div>`;
  firewallStop = window.mountIPBlocklist(content.querySelector('#firewall-blocklist'), { apiRequest: api, isCurrent: current });

  const firewallTabs = ['blocklist', 'login', 'play'].map(key => ({
    button: content.querySelector(`#firewall-tab-${key}`),
    panel: content.querySelector(`#firewall-panel-${key}`)
  }));
  const selectFirewallTab = target => firewallTabs.forEach(({ button, panel }) => {
    const selected = button === target;
    button.setAttribute('aria-selected', String(selected));
    button.tabIndex = selected ? 0 : -1;
    panel.hidden = !selected;
  });
  if (location.hash === '#activity') {
    firewallPlayPage = 0;
    selectFirewallTab(content.querySelector('#firewall-tab-play'));
    window.scrollTo(0, 0);
  }
  firewallTabs.forEach(({ button }, index) => {
    button.addEventListener('click', () => selectFirewallTab(button));
    button.addEventListener('keydown', event => {
      const direction = { ArrowRight: 1, ArrowLeft: -1 }[event.key];
      const next = event.key === 'Home' ? firewallTabs[0].button : event.key === 'End' ? firewallTabs.at(-1).button : direction ? firewallTabs[(index + direction + firewallTabs.length) % firewallTabs.length].button : null;
      if (!next) return;
      event.preventDefault();
      selectFirewallTab(next);
      next.focus();
    });
  });

  const loginBody = content.querySelector('#firewall-login-body'), playBody = content.querySelector('#firewall-play-body');
  const loginError = content.querySelector('#firewall-login-error');
  const playError = content.querySelector('#firewall-play-error');

  let loginSeq = 0, playSeq = 0, displayedPlayPage;
  const renderLogins = async () => {
    const seq = ++loginSeq, page = firewallLoginPage;
    const query = new URLSearchParams({ start: String(page * FIREWALL_PAGE_SIZE), limit: String(FIREWALL_PAGE_SIZE), result: firewallFilters.result });
    if (firewallFilters.ip) query.set('ip', firewallFilters.ip);
    let data, blocklist;
    try { [data, blocklist] = await Promise.all([api('/login-events?' + query.toString()), api('/security/ip-blocklist')]); }
    catch (error) { if (current() && seq === loginSeq) throw error; return; }
    if (!current() || seq !== loginSeq) return;
    const blocked = new Set((blocklist.items || []).map(item => item.network));
    const events = data.events || [], total = Number(data.total) || 0;
    if (page > 0 && !events.length) { firewallLoginPage = 0; return renderLogins(); }
    loginBody.innerHTML = `${events.length ? `<div class="table-wrap audit-table" tabindex="0" role="region" aria-label="登录记录"><table>
        <caption class="sr-only">登录记录</caption>
        <thead><tr><th scope="col">时间</th><th scope="col">账户</th><th scope="col">来源 IP</th><th scope="col">结果</th><th scope="col">操作</th></tr></thead>
        <tbody>${events.map(e => {
          const ip = String(e.ip || '').trim(), isBlocked = ip && blocked.has(ip);
          return `<tr><td data-label="时间" class="mono">${esc(e.created_at)}</td><td data-label="账户">${esc(e.name || '—')}</td><td data-label="来源 IP" class="mono">${esc(ip || '—')}</td><td data-label="结果">${e.success ? '成功' : '失败'}</td><td data-label="操作">${ip ? `<button type="button" class="btn btn-sm" data-block-ip="${esc(ip)}"${isBlocked ? ' disabled aria-disabled="true"' : ''}>${isBlocked ? '已拉黑' : '拉黑'}</button>` : '—'}</td></tr>`;
        }).join('')}</tbody>
      </table></div>${firewallPager('login', page, total)}` : empty('暂无登录记录', '登录成功与失败都会记录。')}`;
  };

  const renderPlays = async () => {
    const seq = ++playSeq, page = firewallPlayPage;
    let data;
    try { data = await api(`/playback-events?start=${page * FIREWALL_PAGE_SIZE}&limit=${FIREWALL_PAGE_SIZE}`); }
    catch (error) {
      if (!current() || seq !== playSeq) return;
      playError.textContent = `播放记录读取失败：${error.message || '请重试'}`;
      playError.hidden = false;
      if (displayedPlayPage === undefined) playBody.innerHTML = '';
      else firewallPlayPage = displayedPlayPage;
      return;
    }
    if (!current() || seq !== playSeq) return;
    playError.hidden = true;
    const items = data.items || [], total = Number(data.total) || 0;
    if (page > 0 && !items.length) { firewallPlayPage = 0; return renderPlays(); }
    displayedPlayPage = page;
    playBody.innerHTML = `${items.length ? `<div class="table-wrap audit-table playback-table" tabindex="0" role="region" aria-label="播放记录"><table>
        <caption class="sr-only">播放记录</caption>
        <thead><tr><th scope="col">影片</th><th scope="col">账户</th><th scope="col">累计次数</th><th scope="col">最近播放</th><th scope="col">最近进度</th><th scope="col">最近事件</th></tr></thead>
        <tbody>${items.map(e => `<tr>
          <td data-label="影片"><span class="playback-movie">${playbackPoster(e)}<strong>${esc(e.movie_title || '#' + e.movie_id)}</strong></span></td>
          <td data-label="账户">${esc(e.user_name || '已删除用户')}</td>
          <td data-label="累计次数" class="mono">${esc(e.play_count)} 次</td>
          <td data-label="最近播放" class="mono"><time datetime="${esc(e.last_at)}">${esc(activityTime(e.last_at, true) || '—')}</time></td>
          <td data-label="最近进度" class="mono">${ticksToClock(e.position_ticks)}</td>
          <td data-label="最近事件">${esc(playbackKindText(e.last_kind))}</td>
        </tr>`).join('')}</tbody>
      </table></div>${firewallPager('play', page, total)}` : empty('暂无播放记录', '开始播放后，记录会显示在这里。')}`;
  };

  const load = async () => {
    loginError.hidden = true;
    try { await Promise.all([renderLogins(), renderPlays()]); }
    catch (error) {
      if (!current()) return;
      loginError.hidden = false;
      loginError.textContent = error.status === 400 ? '请输入有效的 IPv4 或 IPv6 地址；不支持模糊匹配或 CIDR。' : `读取失败：${error.message || '请重试'}`;
    }
  };
  const form = content.querySelector('#firewall-login-filter');
  const apply = async reset => {
    if (!current()) return;
    const controls = [...form.querySelectorAll('button')];
    firewallFilters = reset ? { ip: '', result: 'all' } : { ip: content.querySelector('#firewall-login-ip').value.trim(), result: content.querySelector('#firewall-login-result').value };
    if (reset) {
      content.querySelector('#firewall-login-ip').value = '';
      content.querySelector('#firewall-login-result').value = 'all';
    }
    firewallLoginPage = 0;
    controls.forEach(node => { node.disabled = true; });
    try { await load(); if (gen === pageGen) content.querySelector('#firewall-login-ip')?.focus({ preventScroll: true }); }
    catch (error) {
      if (!current()) return;
      loginError.hidden = false;
      loginError.textContent = error.status === 400 ? '请输入有效的 IPv4 或 IPv6 地址；不支持模糊匹配或 CIDR。' : '筛选读取失败，当前列表未更新，请重试。';
    } finally { controls.forEach(node => { node.disabled = false; }); }
  };
  form.addEventListener('submit', event => { event.preventDefault(); void apply(false); });
  content.querySelector('#firewall-login-reset').addEventListener('click', () => { void apply(true); });
  content.querySelector('#firewall-login-refresh').addEventListener('click', () => { void load(); });
  content.querySelector('#firewall-play-refresh').addEventListener('click', renderPlays);

  loginBody.addEventListener('click', async event => {
    const button = event.target.closest('button[data-block-ip]');
    if (button) {
      if (!current() || button.disabled) return;
      const ip = button.dataset.blockIp;
      button.disabled = true;
      try {
        await api('/security/ip-blocklist', { method: 'POST', body: JSON.stringify({ network: ip }) });
        if (!current()) return;
        toast(`${ip} 已加入黑名单`, 'ok');
        if (firewallStop) { firewallStop(); firewallStop = null; }
        if (current()) firewallStop = window.mountIPBlocklist(content.querySelector('#firewall-blocklist'), { apiRequest: api, isCurrent: current });
        await renderLogins();
      } catch (error) {
        if (!current()) return;
        button.disabled = false;
        toast(error.status === 409 ? '该地址与已有黑名单规则冲突，请检查规则表。' : `拉黑失败：${error.message || '请重试'}`, 'error');
      }
      return;
    }
    const step = event.target.closest('[data-pager="login"] [data-page-step]');
    if (step && !step.disabled) {
      const next = firewallLoginPage + Number(step.dataset.pageStep);
      if (next < 0) return;
      firewallLoginPage = next;
      try { await renderLogins(); } catch (error) { if (current()) toast(error.message || '读取失败', 'error'); }
    }
  });
  playBody.addEventListener('click', async event => {
    const step = event.target.closest('[data-pager="play"] [data-page-step]');
    if (!step || step.disabled) return;
    const next = firewallPlayPage + Number(step.dataset.pageStep);
    if (next < 0 || !current()) return;
    firewallPlayPage = next;
    await renderPlays();
  });
  await load();
}

// 设置页 = 只读服务设置 + API 密钥管理（原独立的「API 密钥」页已并入这里）。
let settingsCategory = 'account';
function mountSettingsCategories(root) {
  const buttons = root.querySelectorAll('[data-settings-category]');
  const panels = root.querySelectorAll('[data-settings-panel]');
  const select = category => {
    settingsCategory = category;
    buttons.forEach(button => button.setAttribute('aria-pressed', String(button.dataset.settingsCategory === category)));
    panels.forEach(panel => { panel.hidden = panel.dataset.settingsPanel !== category; });
  };
  buttons.forEach(button => button.addEventListener('click', () => select(button.dataset.settingsCategory)));
  select(settingsCategory);
}
function bindPasswordForm() {
  document.querySelector('#pw-form')?.addEventListener('submit', async event => {
    event.preventDefault();
    try {
      await fetch('/api/auth/password', { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Emby-Token': token }, body: JSON.stringify({ current_password: document.querySelector('#pw-current').value, new_password: document.querySelector('#pw-new').value }) }).then(async response => {
        if (response.status === 401) { localStorage.removeItem('emby_token'); window.location.replace('/'); throw new Error('登录已失效'); }
        if (!response.ok) { const body = await response.json().catch(() => ({})); throw new Error(body.error || '修改失败'); }
      });
      toast('密码已修改，请重新登录', 'ok');
      localStorage.removeItem('emby_token');
      setTimeout(() => window.location.replace('/'), 800);
    } catch (e) { toast(e.message, 'error'); }
  });
}
async function pageSettings() {
  const gen = pageGen;
  if (!me || !me.is_admin) {
    renderSelfPassword();
    return;
  }
  const [keyData, recovery, users, libs] = await Promise.all([
    api('/apikeys'), api('/recovery'), api('/users'), api('/libraries')
  ]);
  if (gen !== pageGen) return; // 等待期间切走了页面，这次结果作废
  const keys = keyData.items || [];
  const recoveryCount = (recovery.items || []).length;
  const primary = [['account', '账户与安全'], ['users', '用户与授权'], ['notifications', '通知']];
  const maintenance = [['logs', '日志与保留'], ['cache', '图片缓存'], ['collection', '合集封面']];
  if (recoveryCount) primary.push(['recovery', `索引恢复（${recoveryCount}）`]);
  else maintenance.push(['recovery', '索引恢复']);
  const categoryButtons = categories => categories.map(([key, label]) => `<button type="button" class="btn" data-settings-category="${key}" aria-pressed="${key === settingsCategory}">${esc(label)}</button>`).join('');
  content.innerHTML = `
    <div class="settings-layout"><div class="settings-workspace">
    <nav class="settings-nav" aria-label="设置分类">
      ${categoryButtons(primary)}
      <details class="settings-maintenance"${maintenance.some(([key]) => key === settingsCategory) ? ' open' : ''}>
        <summary>维护设置</summary>
        <div class="settings-maintenance-links">${categoryButtons(maintenance)}</div>
      </details>
    </nav>
    <div class="settings-category" data-settings-panel="account">
    <section class="panel">
      <div class="panel-head"><h2>登录会话</h2></div>
      <p class="hint" style="margin:0 0 12px">退出全部会话会让本机与其它设备上的登录令牌立即失效（API 密钥不受影响）；当前页面也会回到登录页。</p>
      <button id="logout-all" class="btn btn-danger">${icon('trash')}<span>退出全部会话</span></button>
    </section>

    <section class="panel" aria-labelledby="pw-title">
      <div class="panel-head"><h2 id="pw-title">修改我的密码</h2></div>
      <form id="pw-form" class="field-grid">
        <div class="field"><label for="pw-current">当前密码</label><input id="pw-current" type="password" required autocomplete="current-password"></div>
        <div class="field"><label for="pw-new">新密码</label><input id="pw-new" type="password" minlength="9" required autocomplete="new-password"></div>
        <div class="form-foot" style="grid-column:1/-1"><button class="btn btn-accent">保存并退出其它会话</button></div>
      </form>
      <p class="hint">修改后当前与其它设备的登录令牌都会失效，需要重新登录。</p>
    </section>
    </div>

    <div class="settings-category" data-settings-panel="users" hidden>
    <section class="panel" aria-labelledby="users-title">
      <div class="panel-head"><h2 id="users-title">用户管理</h2><span class="hint" style="margin:0">共 ${esc(String((users.users || []).length))} 个账户</span></div>
      <div class="table-wrap" tabindex="0" role="region" aria-label="用户管理"><table class="user-table">
        <caption class="sr-only">用户管理</caption>
        <thead><tr><th scope="col">账户</th><th scope="col">角色</th><th scope="col">最后登录</th><th scope="col">媒体库授权</th><th scope="col" class="user-actions-head">操作</th></tr></thead>
        <tbody>${(users.users || []).map(u => `<tr data-user-row="${u.id}">
          <td data-label="账户"><span class="user-identity"><strong class="title">${esc(u.name)}</strong>${u.id === 1 ? '<span class="badge">owner</span>' : ''}</span></td>
          <td data-label="角色"><span class="role-tag${u.is_admin ? ' is-admin' : ''}">${u.is_admin ? '管理员' : '普通用户'}</span></td>
          <td data-label="最后登录" class="mono" title="${esc(u.last_login_at || '')}">${esc(fmtTime(u.last_login_at))}</td>
          <td data-label="媒体库授权"><div class="check-grid">${(libs.items || []).map(l => `<label class="check"><input type="checkbox" data-user-lib="${u.id}" value="${l.Id}"${(u.library_ids || []).includes(l.Id) ? ' checked' : ''}> <span>${esc(l.Name)}</span></label>`).join('') || '—'}</div></td>
          <td data-label="操作" class="user-actions-cell"><div class="row-actions">
            <button class="btn btn-sm" data-user-save="${u.id}">保存授权</button>
            <button class="btn btn-sm" data-user-reset="${u.id}" data-user-name="${esc(u.name)}">重置密码</button>
            <button class="icon-btn danger" data-user-del="${u.id}" title="删除用户" aria-label="删除用户「${esc(u.name)}」"${u.id === 1 ? ' disabled' : ''}>${icon('trash')}</button>
          </div></td>
        </tr>`).join('')}</tbody>
      </table></div>
      <p class="hint user-hint">普通用户默认看不到任何媒体库；在行内勾选后点「保存授权」。删除用户会保留其播放与登录历史。</p>
      <div class="user-create">
        <h3 class="settings-subtitle">创建用户</h3>
        <form id="user-create-form" class="field-grid">
          <div class="field"><label for="user-name">新用户名</label><input id="user-name" name="name" minlength="3" required placeholder="至少 3 个字符"></div>
          <div class="field"><label for="user-pass">初始密码</label><input id="user-pass" name="password" type="password" minlength="9" required placeholder="至少 9 个字符"></div>
          <div class="field field-check"><label class="check"><input id="user-admin" name="is_admin" type="checkbox"> <span>管理员</span></label></div>
          <div class="form-foot"><button class="btn btn-accent">${icon('plus')}<span>创建用户</span></button></div>
        </form>
      </div>
    </section>

    <section class="panel apikey-panel" aria-labelledby="apikey-title">
      <div class="panel-head"><h2 id="apikey-title">Emby API 密钥</h2><span class="hint" style="margin:0">共 ${esc(keyData.total ?? keys.length)} 个 · 仅用于 Emby 兼容接口，不能访问管理面</span></div>
      ${createdAPIKey ? `<div class="warning-block" role="note">新密钥只显示这一次，请立即复制并妥善保存：
        <code id="created-key" class="mono">${esc(createdAPIKey)}</code>
        <div class="row-actions" style="margin-top:8px">
          <button class="btn btn-sm" data-copy-created="${esc(createdAPIKey)}">复制新密钥</button>
          <button class="btn btn-sm" id="dismiss-created-key">我已保存</button>
        </div></div>` : ''}
      <h3 class="apikey-subtitle">已有密钥</h3>
      ${keys.length ? `
        <div class="table-wrap apikey-table" tabindex="0" role="region" aria-label="已有密钥"><table>
          <caption class="sr-only">已有密钥</caption>
          <thead><tr><th scope="col">名称</th><th scope="col">密钥</th><th scope="col">创建时间</th><th scope="col">版本</th><th scope="col">最近轮转</th><th scope="col" style="text-align:right">操作</th></tr></thead>
          <tbody>${keys.map(item => `<tr>
            <td data-label="名称"><strong class="title">${esc(item.name || '—')}</strong></td>
            <td data-label="密钥" class="mono">${esc(item.key_prefix || '—')}…</td>
            <td data-label="创建时间" class="mono">${esc(item.created_at || '—')}</td>
            <td data-label="版本" class="mono">v${esc(item.version || 1)}</td>
            <td data-label="最近轮转" class="mono">${esc(item.rotated_at || '—')}</td>
            <td data-label="操作"><div class="row-actions apikey-actions">
              <button class="btn btn-sm" data-key-rotate="${esc(item.id)}" data-version="${esc(item.version || 1)}" data-name="${esc(item.name || '')}" title="重设/轮转密钥">${icon('refresh')}<span>轮转</span></button>
              <button class="btn btn-sm danger" data-key-delete="${esc(item.id)}" title="删除密钥">${icon('trash')}<span>删除</span></button>
            </div></td>
          </tr>`).join('')}</tbody>
        </table></div>` : empty('还没有 Emby API 密钥', '在下方创建后即可用 X-Emby-Token 调用 Emby 兼容接口（如 /Users、/Items）。')}
      <form id="key-rotate-form" class="apikey-rotate" hidden>
        <h3 class="apikey-subtitle">轮转 <strong id="key-rotate-name">该密钥</strong></h3>
        <div class="field"><label for="key-rotate-reason">原因</label><input id="key-rotate-reason" type="text" maxlength="200" placeholder="如 forgotten / 泄露处置" required></div>
        <div class="form-foot">
          <button class="btn btn-accent" id="key-rotate-submit" type="submit">确认轮转（旧密钥立即失效）</button>
          <button class="btn btn-sm" id="key-rotate-cancel" type="button">取消</button>
        </div>
      </form>
      <h3 class="apikey-subtitle">新建密钥</h3>
      <form id="apikey-form" class="field-grid">
        <div class="field"><label for="key-name">密钥名称</label><input id="key-name" name="name" placeholder="如 yamby / 脚本" required></div>
        <div class="form-foot" style="grid-column:1/-1"><button class="btn btn-accent" id="apikey-submit" type="submit">${icon('plus')}<span>创建</span></button></div>
      </form>
      <p class="hint">调用示例：<code>curl -H "X-Emby-Token: &lt;密钥&gt;" http://host:18080/Users/1/Views</code>，也可用 <code>?api_key=&lt;密钥&gt;</code>。密钥只对 Emby 兼容接口有效，不能用于管理 API；请勿外泄，删除前先确认使用方。</p>
    </section>
    </div>

    <div class="settings-category" data-settings-panel="notifications" hidden>
    <section id="webhook-settings" class="panel" aria-labelledby="webhook-title"></section>
    </div>

    <div class="settings-category" data-settings-panel="logs" hidden>
    <section id="log-settings" class="panel" aria-labelledby="log-settings-title"></section>

    <section class="panel" aria-labelledby="logs-link-title">
      <div class="panel-head"><h2 id="logs-link-title">运行日志</h2><a class="btn btn-sm" href="#logs">打开日志页</a></div>
      <p class="hint" style="margin:0">运行日志已迁到独立的「运行日志」页，按磁盘文件增量读取；设置页只保留日志保存期限与活动记录，不与运行日志混用。</p>
    </section>
    </div>

    <div class="settings-category" data-settings-panel="cache" hidden>
    <section id="image-cache-settings" class="panel" aria-labelledby="image-cache-title"></section>
    </div>

    <div class="settings-category" data-settings-panel="collection" hidden>
    <section id="collection-cover-settings" class="panel" aria-labelledby="cc-title"></section>
    </div>

    <div class="settings-category" data-settings-panel="recovery" hidden>
    <section class="panel">
      <div class="panel-head"><h2>索引恢复</h2><span class="hint" style="margin:0">NFO 已保存但索引未完成的条目</span></div>
      ${recovery.stale_over_7d > 0 ? `<p class="warning-block" role="alert">有 ${esc(String(recovery.stale_over_7d))} 个条目索引未完成已超过 7 天，请尽快打开对应条目处理恢复提示。</p>` : ''}
      ${(recovery.items || []).length ? `
        <div class="table-wrap" tabindex="0" role="region" aria-label="索引恢复"><table>
          <caption class="sr-only">索引恢复</caption>
          <thead><tr><th scope="col">条目</th><th scope="col">首次失败</th><th scope="col">已持续</th><th scope="col">原因</th></tr></thead>
          <tbody>${recovery.items.map(item => `<tr>
            <td><strong class="title">${esc(item.title || '#' + item.movie_id)}</strong></td>
            <td class="mono">${esc(item.first_failed_at)}</td>
            <td class="mono">${esc(String(item.age_days))} 天</td>
            <td class="mono">${esc(item.code)}</td>
          </tr>`).join('')}</tbody>
        </table></div>` : empty('没有待恢复条目', '索引失败时会在这里显示；成功重新索引后自动清除。')}
    </section>
    </div>

    </div></div>`;
  mountSettingsCategories(content);
  const logHost = document.querySelector('#log-settings');
  void mountLogSettings(logHost, api, () => gen === pageGen && logHost.isConnected);
  const webhookHost = document.querySelector('#webhook-settings');
  void mountWebhookSettings(webhookHost, api, () => gen === pageGen && webhookHost.isConnected);
  const imageCacheHost = document.querySelector('#image-cache-settings');
  void mountImageCacheSettings(imageCacheHost, api, () => gen === pageGen && imageCacheHost.isConnected);
  const collectionCoverHost = document.querySelector('#collection-cover-settings');
  void mountCollectionCoverSettings(collectionCoverHost, api, () => gen === pageGen && collectionCoverHost.isConnected);
  document.querySelector('#apikey-form').addEventListener('submit', async event => {
    event.preventDefault();
    const submit = document.querySelector('#apikey-submit');
    if (submit.disabled) return;
    const name = String(new FormData(event.target).get('name') || '').trim();
    const requestIdentity = token;
    const label = submit.innerHTML;
    submit.disabled = true;
    submit.textContent = '创建中…';
    try {
      const created = await api('/apikeys', { method: 'POST', body: JSON.stringify({ name }) });
      if (gen !== pageGen || localStorage.getItem('emby_token') !== requestIdentity) return;
      createdAPIKey = created.key || null;
      settingsCategory = 'users';
      toast('密钥已创建');
      refreshPage(pageSettings, gen);
    }
    catch (e) {
      if (gen === pageGen && localStorage.getItem('emby_token') === requestIdentity) {
        toast(e.message, 'error');
        submit.disabled = false;
        submit.innerHTML = label;
      }
    }
  });
  const logoutAll = document.querySelector('#logout-all');
  if (logoutAll) logoutAll.addEventListener('click', async () => {
    if (!confirm('退出全部登录会话？其它设备需要重新登录，API 密钥不受影响。')) return;
    try {
      const result = await api('/access-tokens', { method: 'DELETE' });
      toast(`已退出 ${result.revoked} 个会话`, 'ok');
      clearSessionView();
      localStorage.removeItem('emby_token');
      token = null;
      window.location.replace('/');
    } catch (e) { toast(e.message, 'error'); }
  });
  document.querySelectorAll('[data-copy-created]').forEach(button => button.addEventListener('click', async () => {
    try { await navigator.clipboard.writeText(button.dataset.copyCreated); toast('新密钥已复制', 'ok'); }
    catch { toast('复制失败，请手动选择', 'error'); }
  }));
  const dismissKey = document.querySelector('#dismiss-created-key');
  if (dismissKey) dismissKey.addEventListener('click', () => { createdAPIKey = null; refreshPage(pageSettings, gen); });
  document.querySelectorAll('[data-copy]').forEach(button => button.addEventListener('click', async () => {
    try { await navigator.clipboard.writeText(button.dataset.copy); toast('已复制密钥', 'ok'); }
    catch { toast('复制失败，请手动选择', 'error'); }
  }));
  const rotateForm = document.querySelector('#key-rotate-form');
  const rotateReason = document.querySelector('#key-rotate-reason');
  const rotateSubmit = document.querySelector('#key-rotate-submit');
  const rotateCancel = document.querySelector('#key-rotate-cancel');
  let rotateTarget = null;
  document.querySelectorAll('[data-key-rotate]').forEach(button => button.addEventListener('click', () => {
    if (rotateSubmit.disabled) return;
    rotateTarget = { id: button.dataset.keyRotate, version: Number(button.dataset.version) || 1 };
    document.querySelector('#key-rotate-name').textContent = button.dataset.name || '该密钥';
    rotateForm.hidden = false;
    rotateReason.value = '';
    rotateReason.focus();
  }));
  rotateCancel.addEventListener('click', () => {
    if (rotateSubmit.disabled) return;
    rotateTarget = null;
    rotateForm.hidden = true;
    rotateReason.value = '';
  });
  rotateForm.addEventListener('submit', async event => {
    event.preventDefault();
    if (!rotateTarget || rotateSubmit.disabled) return;
    const stable = String(rotateTarget.id).replace(/^ak_/, '');
    const ifMatch = `"ak-${stable}-${rotateTarget.version}"`;
    const body = JSON.stringify({ reason: String(rotateReason.value || '').trim() });
    const requestIdentity = token;
    const requestGen = gen;
    rotateSubmit.disabled = true;
    rotateCancel.disabled = true;
    rotateReason.disabled = true;
    rotateSubmit.textContent = '轮转中…';
    try {
      const rotated = await api('/apikeys/' + encodeURIComponent(rotateTarget.id) + '/rotate', {
        method: 'POST', body, headers: { 'If-Match': ifMatch }
      });
      if (requestGen !== pageGen || localStorage.getItem('emby_token') !== requestIdentity) return;
      createdAPIKey = rotated.key || null;
      toast('密钥已轮转，旧密钥已立即失效', 'ok');
      refreshPage(pageSettings, gen);
    } catch (e) {
      if (requestGen !== pageGen || localStorage.getItem('emby_token') !== requestIdentity) return;
      if (e.code === 'API_KEY_VERSION_STALE') {
        toast('密钥版本已变化，已刷新列表；请确认后重新操作', 'error');
        refreshPage(pageSettings, gen);
        return;
      }
      toast(e.message, 'error');
      rotateSubmit.disabled = false;
      rotateCancel.disabled = false;
      rotateReason.disabled = false;
      rotateSubmit.textContent = '确认轮转（旧密钥立即失效）';
    }
  });
  document.querySelectorAll('[data-key-delete]').forEach(button => button.addEventListener('click', async () => {
    if (!confirm('删除该 API 密钥？使用它的客户端将立即失效。')) return;
    try { await api('/apikeys/' + encodeURIComponent(button.dataset.keyDelete), { method: 'DELETE' }); toast('密钥已删除', 'ok'); refreshPage(pageSettings, gen); }
    catch (e) { toast(e.message, 'error'); }
  }));
  document.querySelector('#user-create-form')?.addEventListener('submit', async event => {
    event.preventDefault();
    const data = new FormData(event.target);
    const body = { name: String(data.get('name') || '').trim(), password: String(data.get('password') || ''), is_admin: data.get('is_admin') === 'on' };
    try { await api('/users', { method: 'POST', body: JSON.stringify(body) }); toast('用户已创建'); refreshPage(pageSettings, gen); }
    catch (e) { toast(e.message, 'error'); }
  });
  document.querySelectorAll('[data-user-save]').forEach(button => button.addEventListener('click', async () => {
    const id = button.dataset.userSave;
    const checked = Array.from(document.querySelectorAll(`[data-user-lib="${id}"]:checked`)).map(input => Number(input.value));
    try { await api('/users/' + id + '/libraries', { method: 'PUT', body: JSON.stringify({ library_ids: checked }) }); toast('媒体库授权已保存', 'ok'); }
    catch (e) { toast(e.message, 'error'); }
  }));
  document.querySelectorAll('[data-user-reset]').forEach(button => button.addEventListener('click', async () => {
    const value = prompt(`为 ${button.dataset.userName} 设置新密码（至少 9 个字符）：`);
    if (!value) return;
    try { await api('/users/' + button.dataset.userReset, { method: 'PUT', body: JSON.stringify({ password: value }) }); toast('密码已重置，该用户的登录会话已失效', 'ok'); }
    catch (e) { toast(e.message, 'error'); }
  }));
  document.querySelectorAll('[data-user-del]').forEach(button => button.addEventListener('click', async () => {
    if (!confirm('删除该用户？其播放与登录历史会保留并标注已删除，令牌立即失效。')) return;
    try { await api('/users/' + button.dataset.userDel, { method: 'DELETE' }); toast('用户已删除'); refreshPage(pageSettings, gen); }
    catch (e) { toast(e.message, 'error'); }
  }));
  bindPasswordForm();
}

// renderSelfPassword 是普通用户的设置页：没有服务配置/密钥/用户管理，只有改密。
function renderSelfPassword() {
  content.innerHTML = `
    <section class="panel">
      <div class="panel-head"><h2>账户</h2><span class="hint" style="margin:0">${esc(me ? me.name : '')}</span></div>
      <p class="hint">普通用户通过 Emby 客户端观看；服务配置与用户管理仅管理员可见。</p>
    </section>
    <section class="panel">
      <div class="panel-head"><h2>修改我的密码</h2></div>
      <form id="pw-form" class="field-grid">
        <div class="field"><label for="pw-current">当前密码</label><input id="pw-current" type="password" required autocomplete="current-password"></div>
        <div class="field"><label for="pw-new">新密码</label><input id="pw-new" type="password" minlength="9" required autocomplete="new-password"></div>
        <div class="form-foot" style="grid-column:1/-1"><button class="btn btn-accent">保存并退出其它会话</button></div>
      </form>
    </section>`;
  bindPasswordForm();
}

/* ---------------------------------------------------------------- 任务中心 */
let tasksPoll = null;
function stopTasksPolling() { if (tasksPoll) { clearTimeout(tasksPoll); tasksPoll = null; } }

// 任务结果是各执行器自己的 JSON；这里只呈现常见计数，未知形状保留原文摘要。
function scanLibrarySummary(items) {
  const reasons = {
    empty_inventory: '目录为空，请先检查媒体盘是否挂载',
    incomplete_inventory: '文件清单不完整，请检查跳过的文件',
    scan_error: '扫描未完成，请检查挂载、目录权限和任务错误',
    not_attempted: '前一媒体库扫描失败，本库未扫描'
  };
  return `<ul class="scan-library-results">${items.map(item => {
    const query = new URLSearchParams({ library_id: item.library_item_id, status: 'pending' });
    const cleanup = item.cleanup_performed ? '已执行缺失索引清理检查' : `未执行缺失索引清理：${reasons[item.cleanup_reason] || '清理结果未确认'}`;
    return `<li><strong>${esc(item.name)}</strong> · 新增 ${esc(item.added)} · 索引更新 ${esc(item.updated)} · 删除 ${esc(item.deleted)}
      ${item.source_updated ? ` · 播放源变更 ${esc(item.source_updated)}` : ''}
      ${item.materials_updated ? ` · 仅资料更新 ${esc(item.materials_updated)}` : ''}
      ${item.unknown_updated ? ` · 原因未判定 ${esc(item.unknown_updated)}` : ''}
      ${item.added_pending ? ` · <a href="?${esc(query.toString())}#items">新增待处理 ${esc(item.added_pending)}（查看本库待处理）</a>` : ''}
      <br><span class="hint">${esc(cleanup)}</span></li>`;
  }).join('')}</ul>`;
}

function taskResultText(result) {
  if (!result || typeof result !== 'object') return '—';
  const parts = [];
  const add = (key, label) => { if (typeof result[key] === 'number') parts.push(`${label} ${result[key]}`); };
  add('added', '新增'); add('updated', '更新'); add('deleted', '删除');
  add('success', '成功'); add('pending', '待处理'); add('failed', '失败'); add('skipped', '跳过');
  add('nfo_count', 'NFO'); add('extra_backdrop_count', '缩略图');
  if (parts.length) return parts.join(' · ');
  const keys = Object.keys(result);
  if (!keys.length) return '—';
  const text = JSON.stringify(result);
  return text.length > 120 ? text.slice(0, 117) + '…' : text;
}

function taskState(item) {
  const badge = `<span class="badge ${esc(item.status)}">${esc(RUN_STATUS_TEXT[item.status] || item.status)}</span>`;
  const probe = item.type === 'probe';
  const live = item.progress;
  const progress = live || (probe && item.result?.total > 0 ? item.result : null);
  if (!progress) return badge;

  const { done, total, library_index, libraries, cancelled, aborted } = progress;
  const scope = library_index ? `媒体库 ${library_index} / ${libraries} · ` : '';
  const count = total > 0
    ? `${cancelled || aborted ? '中止时已处理' : '已处理'} ${done} / ${total}${probe ? ' 个文件' : ''}`
    : '正在统计总数…';
  const label = libraries ? '当前媒体库扫描进度' : '本轮处理进度';
  return `<div class="task-state">${badge}<div class="task-state-progress">
    <span>${esc(scope + count)}</span>
    ${live && total > 0 ? `<progress class="task-progress-fill" value="${esc(done)}" max="${esc(total)}" aria-label="${label}"></progress>` : ''}
  </div></div>`;
}

async function pageTasks() {
  const gen = pageGen;
  stopTasksPolling();
  let items = [], running = false, historyError = false, loading = false;

  content.innerHTML = `
    <section class="panel task-records">
      <div class="panel-head"><h2>任务记录</h2>
        <div class="panel-actions">
          <select id="task-type" aria-label="任务类型"><option value="">全部类型</option>${Object.entries(TASK_TYPE_TEXT).map(([value, text]) => `<option value="${esc(value)}">${esc(text)}</option>`).join('')}</select>
          <select id="task-status" aria-label="任务状态"><option value="">全部状态</option>${Object.entries(RUN_STATUS_TEXT).map(([value, text]) => `<option value="${esc(value)}">${esc(text)}</option>`).join('')}</select>
          <a class="btn btn-sm" href="#scheduled">计划任务</a>
          <button id="task-refresh" class="btn btn-sm">${icon('refresh')}<span>刷新</span></button>
        </div>
      </div>
      <p class="hint">最近 100 条任务摘要，数据库保留 500 条；扫描、探测的提交入口分别在对应页面。</p>
      <div id="task-table"><p class="hint">加载中…</p></div>
    </section>`;

  const current = () => gen === pageGen;
  function render() {
    const box = document.querySelector('#task-table');
    if (!box) return;
    const type = document.querySelector('#task-type')?.value || '';
    const status = document.querySelector('#task-status')?.value || '';
    const shown = items.filter(item => (!type || item.type === type) && (!status || item.status === status));
    box.innerHTML = shown.length
      ? `<div class="table-wrap task-table" tabindex="0" role="region" aria-label="任务记录"><table>
          <caption class="sr-only">任务记录</caption>
          <thead><tr><th scope="col">ID</th><th scope="col">类型</th><th scope="col">状态</th><th scope="col">开始时间</th><th scope="col">结束时间</th><th scope="col">结果</th><th scope="col">错误</th></tr></thead>
          <tbody>${shown.map(item => `
            <tr>
              <td class="mono" data-label="ID">${esc(String(item.id))}</td>
              <td data-label="类型">${esc(TASK_TYPE_TEXT[item.type] || item.type || '未知任务')}</td>
              <td data-label="状态">${taskState(item)}</td>
              <td class="mono" data-label="开始时间">${esc(fmtTime(item.started_at))}</td>
              <td class="mono" data-label="结束时间">${esc(fmtTime(item.ended_at))}</td>
              <td data-label="结果">${esc(taskResultText(item.result))}${item.result?.library_results?.length ? `<details><summary>按媒体库查看</summary>${scanLibrarySummary(item.result.library_results)}</details>` : ''}</td>
              <td class="mono" data-label="错误">${esc(item.error || '—')}</td>
            </tr>`).join('')}</tbody>
        </table></div>`
      : empty('暂无任务', '执行扫描或探测后，这里会出现任务摘要。');
    if (historyError) box.insertAdjacentHTML('beforeend', '<p class="hint">历史摘要暂时不可读，当前只显示本进程内的任务。</p>');
  }

  async function load() {
    if (loading) return;
    stopTasksPolling();
    loading = true;
    try {
      const data = await api('/tasks');
      if (!current()) return;
      items = data.items || [];
      running = !!data.running;
      historyError = !!data.history_error;
      render();
    } catch (error) {
      if (!current()) return;
      const box = document.querySelector('#task-table');
      if (box) box.innerHTML = `<p role="alert">${esc(error.message || '读取任务失败')}</p>`;
      return;
    } finally {
      loading = false;
    }
    if (current() && running) tasksPoll = setTimeout(() => { void load(); }, 5000);
  }

  document.querySelector('#task-refresh').addEventListener('click', () => { void load(); });
  document.querySelector('#task-type').addEventListener('change', render);
  document.querySelector('#task-status').addEventListener('change', render);
  await load();
}

/* ---------------------------------------------------------------- 刮削 */
// 配置存 DB（config.yaml 不设 scrape 段）；密钥只写不回显，读取时返回掩码。
async function pageScrape() {
  stopScrapePolling();
  stopTranslationPolling();
  if (!me?.is_admin) { content.innerHTML = empty('仅管理员可运行资料处理任务'); return; }
  const gen = pageGen;
  const [settings, libs] = await Promise.all([api('/scrape/settings'), api('/libraries')]);
  const libraries = libs.items || [];
  const tr = settings.translate || {};
  if (gen !== pageGen) return; // 等待期间切走了页面，这次结果作废
  const libOptions = libraries.map(lib => `<option value="${esc(lib.Id)}">${esc(lib.Name)}</option>`).join('');

  content.innerHTML = `
    <div class="scrape-layout"><div class="scrape-tools-grid">
    <section class="panel intake-run-card" id="intake-run-card" aria-labelledby="intake-heading">
      <div class="panel-head"><div><p class="eyebrow">MEDIA INTAKE</p><h2 id="intake-heading">媒体入库</h2></div>
        <a class="btn" href="?status=pending#items">待处理媒体 →</a>
      </div>
      <p class="hint">扫描后，服务端会自动为已开启该功能的媒体库中本次新发现且没有 NFO 的影片补齐资料。</p>
      <div class="filters intake-controls">
        <label class="field">扫描范围<select id="intake-library"><option value="">全部媒体库</option>${libOptions}</select></label>
        <button id="intake-scan" class="btn btn-accent" type="button"${libraries.length && !(typeof scanBlocked !== 'undefined' && scanBlocked) ? '' : ' disabled'}>${icon('refresh')}<span>开始扫描入库</span></button>
        <a class="btn" href="#libraries">媒体库管理</a>
      </div>
    </section>
    <section id="scrape-progress" class="panel scrape-shared-progress" aria-label="刮削与头像共用任务进度" hidden>
      <div class="panel-head"><h2>当前刮削 / 头像任务</h2><button id="scrape-cancel" class="btn btn-sm" disabled>中止当前任务</button></div>
      <div class="scan-progress-head"><strong id="scrape-progress-title">刮削中…</strong><span id="scrape-progress-count"></span></div>
      <progress class="task-progress-fill" id="scrape-progress-fill" max="100" aria-labelledby="scrape-progress-title" aria-describedby="scrape-progress-count">刮削进度</progress>
      <small id="scrape-progress-detail"></small>
      <details id="scrape-failures" hidden><summary>失败/待确认样例</summary><ul></ul></details>
    </section>
    <div id="scrape-progress-announcement" class="sr-only" role="status" aria-atomic="true"></div>
    <div class="scrape-operation-stack" role="group" aria-label="刮削管理">
    <section class="panel" id="scrape-run-card">
      <div class="panel-head"><h2>手动刮削</h2>
        <div class="panel-actions"><span class="hint" id="scrape-count" style="margin:0"></span></div>
      </div>
      <div class="filters">
        <select id="sc-lib" aria-label="媒体库"><option value="0">全部媒体库</option>${libOptions}</select>
        <label class="check"><input id="sc-only-missing" type="checkbox" checked> 仅处理缺失元数据的影片</label>
        <label class="check"><input id="sc-force" type="checkbox"> 本次强制覆盖</label>
        <button id="scrape-start" class="btn btn-accent btn-sm" disabled>${icon('film')}<span>开始刮削</span></button>
      </div>
      <p class="hint">批量与定时为全自动：遇到「非番号精确命中」会跳过并标记「待人工确认」，可在媒体墙按刮削结果筛出后逐条手动处理。</p>
    </section>

    <details class="panel disclosure" id="avatar-card">
      <summary class="disclosure-summary">补演员头像</summary>
      <div class="disclosure-body">
      <p class="hint">使用 MetaTube 补缺失头像，不能与影片刮削同时运行。进度在下方查看。</p>
      <form id="avatar-form" class="field-grid">
        <div class="field"><label for="avatar-library">媒体库范围</label><select id="avatar-library"><option value="0">全部媒体库</option>${libOptions}</select></div>
        <div class="field"><label for="avatar-limit">演员数量上限（0 为不限）</label><input id="avatar-limit" type="number" min="0" max="100000" step="1" value="0"></div>
        <div class="form-foot"><button type="submit" id="avatar-start" class="btn" disabled>${icon('plus')}<span>补演员头像</span></button></div>
      </form>
      </div>
    </details>
    </div>
    <details class="panel disclosure" id="translation-card"><summary class="disclosure-summary">独立翻译任务</summary><div class="disclosure-body"><p class="hint">此处只执行一次。需要定时运行，请在<a href="#scheduled">计划任务</a>配置并启用调度；翻译连接在下方设置。</p><div class="field-grid">
    <div class="field"><label for="translate-library">范围</label><select id="translate-library"><option value="0">全部媒体库（启动前需确认）</option>${(libs.items || []).map(lib => `<option value="${esc(lib.Id)}">${esc(lib.Name)}</option>`).join('')}</select></div>
    <div class="field"><label for="translate-limit">数量上限（0 为不限）</label><input id="translate-limit" type="number" min="0" max="100000" step="1" value="0"></div></div>${translationWidget('translate-task')}</div></details>
    <details class="panel disclosure scrape-configuration" id="scrape-configuration">
      <summary class="disclosure-summary">服务连接与刮削策略（含共享翻译服务）</summary>
      <div class="disclosure-body">
      <div class="panel-head"><h2>服务连接与刮削策略</h2>
        <div class="panel-actions">
          <button id="test-metatube" class="btn btn-sm">${icon('probe')}<span>测试 MetaTube</span></button>
          <button id="test-translate" class="btn btn-sm">${icon('probe')}<span>测试翻译</span></button>
        </div>
      </div>
      <form id="scrape-form" class="field-grid">
        <div class="field full"><label for="sc-url">MetaTube 地址</label>
          <input id="sc-url" class="mono" placeholder="https://metatube.example.com" value="${esc(settings.metatube_url || '')}"></div>
        <div class="field full"><label for="sc-token">MetaTube Token</label>
          <input id="sc-token" class="mono" placeholder="${settings.metatube_token ? '已配置（留空表示不修改）' : 'Bearer token'}" value="${esc(settings.metatube_token || '')}"></div>
        <div class="field"><label for="sc-timeout">请求超时（秒）</label>
          <input id="sc-timeout" type="number" min="1" max="600" value="${esc(settings.timeout_seconds ?? 30)}"></div>
        <div class="field"><label for="sc-concurrency">并发数</label>
          <input id="sc-concurrency" type="number" min="1" max="8" value="${esc(settings.concurrency ?? 2)}"></div>
        <div class="field"><label for="sc-quality">图片质量</label>
          <input id="sc-quality" type="number" min="1" max="100" value="${esc(settings.image_quality ?? 90)}"></div>
        <div class="field full"><label for="sc-avatars">头像目录</label>
          <input id="sc-avatars" class="mono" value="${esc(settings.avatars_dir || '')}" placeholder="留空 = 与数据库同级 avatars/"></div>
        <div class="field"><label>图片下载</label>
          <label class="check"><input id="sc-images" type="checkbox"${settings.download_images ? ' checked' : ''}> 下载并写入海报/背景图</label></div>
        <div class="field"><label>默认覆盖策略</label>
          <label class="check"><input id="sc-overwrite" type="checkbox"${settings.overwrite ? ' checked' : ''}> 强制覆盖（默认只补缺失）</label></div>

        <div class="field full"><label style="color:var(--accent)">共享翻译服务（独立翻译与刮削共用连接）</label></div>
        <p class="hint field full">以下连接也供独立翻译使用；标题/简介开关仅控制刮削内嵌翻译，不限制独立翻译任务。</p>
        <div class="field"><label>刮削时翻译标题</label>
          <label class="check"><input id="tr-title" type="checkbox"${tr.title ? ' checked' : ''}> 译文写入 Title</label></div>
        <div class="field"><label>翻译简介</label>
          <label class="check"><input id="tr-summary" type="checkbox"${tr.summary ? ' checked' : ''}> 译文写入 Plot</label></div>
        <div class="field"><label for="tr-lang">目标语言</label>
          <input id="tr-lang" class="mono" value="${esc(tr.target_lang || 'ZH')}" placeholder="ZH / ZH-HANT / JA"></div>
        <div class="field"><label for="tr-timeout">翻译超时（秒）</label>
          <input id="tr-timeout" type="number" min="1" max="300" value="${esc(tr.timeout_seconds ?? 30)}"></div>
        <div class="field full"><label for="tr-url">翻译服务地址</label>
          <input id="tr-url" class="mono" placeholder="http://127.0.0.1:8080" value="${esc(tr.api_url || '')}"></div>
        <div class="field full"><label for="tr-key">翻译网关 Token</label>
          <input id="tr-key" class="mono" placeholder="${tr.api_key ? '已配置（留空表示不修改）' : 'gateway_token'}" value="${esc(tr.api_key || '')}"></div>
        <div class="form-foot" style="grid-column:1/-1">
          <button id="scrape-save" class="btn btn-accent" type="submit">${icon('plus')}<span>保存并即时生效</span></button>
          <span class="hint" style="margin:0">保存后无需重启；密钥留空表示不修改。</span>
        </div>
      </form>
    </div></details></div></div>`;
  const translationRoot = document.querySelector('#translate-task');
  mountTranslation(translationRoot, () => ({ library_id: Number(document.querySelector('#translate-library').value), limit: Number(document.querySelector('#translate-limit').value) }), () => document.querySelector('#translate-task') === translationRoot);

  const num = id => Number(document.querySelector(id).value) || 0;
  const identity = token;
  document.querySelector('#intake-scan').addEventListener('click', () => {
    const libraryID = document.querySelector('#intake-library').value;
    void runScan(libraryID || undefined, (taskID, result) => {
      if (gen !== pageGen || identity !== token || localStorage.getItem('emby_token') !== identity) return;
      const awaitingDiscovery = result === undefined;
      if (awaitingDiscovery) renderScrapeProgress(null);
      startScrapePolling(false, taskID, awaitingDiscovery);
    });
  });
  document.querySelector('#scrape-form').addEventListener('submit', async event => {
    event.preventDefault();
    const body = {
      metatube_url: document.querySelector('#sc-url').value,
      metatube_token: document.querySelector('#sc-token').value,
      timeout_seconds: num('#sc-timeout'),
      concurrency: num('#sc-concurrency'),
      image_quality: num('#sc-quality'),
      avatars_dir: document.querySelector('#sc-avatars').value,
      download_images: document.querySelector('#sc-images').checked,
      overwrite: document.querySelector('#sc-overwrite').checked,
      translate: {
        title: document.querySelector('#tr-title').checked,
        summary: document.querySelector('#tr-summary').checked,
        target_lang: document.querySelector('#tr-lang').value,
        api_url: document.querySelector('#tr-url').value,
        api_key: document.querySelector('#tr-key').value,
        timeout_seconds: num('#tr-timeout')
      }
    };
    try { await api('/scrape/settings', { method: 'PUT', body: JSON.stringify(body) }); toast('配置已保存并即时生效'); refreshPage(pageScrape, gen); }
    catch (e) { toast(e.message, 'error'); }
  });

  const testTarget = async target => {
    try {
      const result = await api('/scrape/test', { method: 'POST', body: JSON.stringify({ target }) });
      toast(result.ok ? `${result.detail}（${result.elapsed_ms}ms）` : `连接失败：${result.error}`, result.ok ? 'ok' : 'error');
    } catch (e) { toast(e.message, 'error'); }
  };
  document.querySelector('#test-metatube').addEventListener('click', () => testTarget('metatube'));
  document.querySelector('#test-translate').addEventListener('click', () => testTarget('translate'));

  const refreshCount = async () => {
    const q = new URLSearchParams({ library_id: document.querySelector('#sc-lib').value, only_missing: String(document.querySelector('#sc-only-missing').checked) });
    try {
      const result = await api('/scrape/candidates?' + q.toString());
      document.querySelector('#scrape-count').textContent = `本次将处理 ${result.total} 条`;
    } catch { /* ignore */ }
  };
  document.querySelector('#sc-lib').addEventListener('change', refreshCount);
  document.querySelector('#sc-only-missing').addEventListener('change', refreshCount);
  refreshCount();

  document.querySelector('#scrape-start').addEventListener('click', async () => {
    const body = {
      library_id: Number(document.querySelector('#sc-lib').value) || 0,
      only_missing: document.querySelector('#sc-only-missing').checked,
      overwrite: document.querySelector('#sc-force').checked
    };
    try {
      const result = await api('/scrape/run', { method: 'POST', body: JSON.stringify(body) });
      toast(`刮削已启动（${result.total} 条）`);
      if (gen === pageGen) startScrapePolling(true);
    } catch (e) { toast(e.message, 'error'); }
  });
  document.querySelector('#avatar-form').addEventListener('submit', async event => {
    event.preventDefault();
    try {
      const result = await api('/scrape/avatars', { method: 'POST', body: JSON.stringify({ library_id: Number(document.querySelector('#avatar-library').value) || 0, limit: Number(document.querySelector('#avatar-limit').value) || 0 }) });
      toast(`头像任务已启动（${result.total} 个演员）`);
      if (gen === pageGen) startScrapePolling(true);
    } catch (e) { toast(e.message, 'error'); }
  });
  document.querySelector('#scrape-cancel').addEventListener('click', async () => {
    try { await api('/scrape/cancel', { method: 'POST' }); toast('已请求中止'); }
    catch (e) { toast(e.message, 'error'); }
  });

  // 首次查询也走有超时/鉴权分类的观察器，不能在页面初始化外单独悬挂。
  const progressEls = scrapeEls();
  progressEls.panel.hidden = false;
  progressEls.detail.textContent = '正在读取进度，任务状态未确认…';
  startScrapePolling();
}

let scrapeTimer = null;

function scrapeEls() {
  return {
    panel: document.querySelector('#scrape-progress'),
    title: document.querySelector('#scrape-progress-title'),
    count: document.querySelector('#scrape-progress-count'),
    fill: document.querySelector('#scrape-progress-fill'),
    detail: document.querySelector('#scrape-progress-detail'),
    failures: document.querySelector('#scrape-failures'),
    announcement: document.querySelector('#scrape-progress-announcement')
  };
}

// 保留原有真值归一化：负 total 仍参与计算，百分比仅限制上界。
function progressCounts(p) {
  const total = p.total || 0;
  const done = p.done || 0;
  const percent = total ? Math.min(100, Math.round(done / total * 100)) : 100;
  return { total, done, percent };
}

function renderTaskProgress(el, p, fallback, sampleLabel, announce) {
  const { total, done, percent } = progressCounts(p);
  el.count.textContent = total ? `${done}/${total}` : String(done);
  if (p.running && (!total || !Number.isFinite(percent))) el.fill.removeAttribute('value');
  else el.fill.setAttribute('value', String(Number.isFinite(percent) ? Math.max(0, percent) : 100));
  const parts = [];
  if (p.success) parts.push(`成功 ${p.success}`);
  if (p.skipped) parts.push(`跳过 ${p.skipped}`);
  if (p.failed) parts.push(`失败 ${p.failed}`);
  if (p.running && p.current) parts.push(`当前 ${p.current}`);
  if (p.error) parts.push(`错误：${p.error}`);
  el.detail.textContent = parts.join(' · ') || (p.running ? fallback : '');
  const samples = p.failures || [];
  el.failures.hidden = !samples.length;
  const summary = el.failures.querySelector('summary');
  const title = `${sampleLabel}（${samples.length}）`;
  if (summary.textContent !== title) summary.textContent = title;
  const list = el.failures.querySelector('ul');
  if (list.children.length !== samples.length || samples.some((line, index) => list.children[index].textContent !== line)) {
    list.innerHTML = samples.map(line => `<li class="mono">${esc(line)}</li>`).join('');
  }
  if (announce) el.announcement.textContent = [el.title.textContent, ...parts].join(' · ');
  else if (p.running && el.announcement.textContent) el.announcement.textContent = '';
}

function renderScrapeProgress(p, announce = false) {
  const el = scrapeEls();
  if (!el.panel) return;
  document.querySelector('#scrape-start').disabled = !p || p.running;
  document.querySelector('#avatar-start').disabled = !p || p.running;
  document.querySelector('#scrape-cancel').disabled = !p?.running;
  if (!p || (!p.running && !p.finished_at)) { el.panel.hidden = true; return; }
  el.panel.hidden = false;
  const avatar = p.kind === 'scrape_avatars';
  const discovery = p.kind === 'scan_discovery';
  const label = avatar ? '头像补全' : (discovery ? '自动刮削' : '刮削');
  el.title.textContent = p.running ? (avatar ? '正在补演员头像' : (discovery ? '正在自动刮削新媒体' : '正在刮削'))
    : `${label}${p.cancelled ? '已中止' : (p.error || p.failed ? '结束（存在错误）' : '结束')}`;
  renderTaskProgress(el, p, discovery ? '正在为本次扫描发现的新媒体补齐资料…' : '正在处理…', '失败/待确认样例', announce);
  if (discovery && p.scan_task_id) el.detail.textContent = `来源扫描 #${p.scan_task_id} · ${el.detail.textContent}`.replace(/ · $/, '');
}

// 每次请求完成后才安排下一次；stop仅停止观察，不取消后台任务。
function startProgressPolling(path, onProgress, onUnavailable, keepObserving = () => false, readProgress = api) {
  let stopped = false, timer = null, request = null, deadline = null, delay = 1500;
  function stop() {
    stopped = true;
    if (timer !== null) clearTimeout(timer);
    if (deadline !== null) clearTimeout(deadline);
    if (request) request.abort();
  }
  async function tick() {
    if (stopped) return;
    timer = null;
    const controller = new AbortController();
    request = controller;
    deadline = setTimeout(() => controller.abort(), 10000);
    try {
      const p = await readProgress(path, { signal: controller.signal });
      if (stopped) return;
      if (controller.signal.aborted) throw new Error('progress timeout');
      if (!p || typeof p.running !== 'boolean') throw new Error('invalid progress');
      onProgress(p);
      delay = 1500;
      if (!p.running && !keepObserving(p)) { stop(); return; }
    } catch (error) {
      if (stopped) return;
      const denied = error.status === 401 || error.status === 403;
      delay = Math.min(delay * 2, 15000);
      onUnavailable(denied ? null : delay, error);
      if (denied) stopped = true;
    } finally {
      if (deadline !== null) clearTimeout(deadline);
      deadline = null;
      request = null;
    }
    if (!stopped) timer = setTimeout(tick, delay);
  }
  timer = setTimeout(tick, 0);
  return stop;
}

function observeScrapeProgress(onProgress, onUnavailable, keepObserving = () => false) {
  const poll = () => startProgressPolling('/scrape/progress', onProgress, onUnavailable, keepObserving);
  if (typeof ReadableStream === 'undefined') return poll();
  const controller = new AbortController(), identity = token;
  let stopped = false, terminal = false, denied = false, deadline, stopFallback;
  const current = () => !stopped && token === identity && localStorage.getItem('emby_token') === identity;
  const armDeadline = () => {
    clearTimeout(deadline);
    deadline = setTimeout(() => controller.abort(), 15000);
  };
  void (async () => {
    armDeadline();
    try {
      const response = await fetch('/api/admin/scrape/progress/stream', {
        headers: { 'X-Emby-Token': identity }, cache: 'no-store', signal: controller.signal
      });
      if (!current()) return;
      denied = response.status === 401 || response.status === 403;
      if (!response.ok || !response.headers.get('Content-Type')?.startsWith('text/event-stream') || !response.body) return;
      const reader = response.body.getReader();
      const decode = new TextDecoder();
      const parse = createSSEParser((event, raw) => {
        if (!current() || terminal || denied) return;
        const data = JSON.parse(raw);
        if (event === 'error') {
          denied = ['AUTH_INVALID', 'ADMIN_REQUIRED', 'API_KEY_SCOPE'].includes(data.code);
          throw new Error('progress stream ended');
        }
        if (event !== 'progress' || typeof data.running !== 'boolean') return;
        terminal = !data.running && !keepObserving(data);
        onProgress(data);
      });
      try {
        while (current() && !terminal) {
          const { done, value } = await reader.read();
          if (done || !current()) break;
          armDeadline(); // includes server heartbeat comments
          parse(decode.decode(value, { stream: true }));
        }
      } finally { reader.releaseLock(); }
    } catch {
      // A broken or buffered stream is read-only; fall back without retrying a mutation.
    } finally {
      clearTimeout(deadline);
      controller.abort();
      if (current() && denied) onUnavailable(null);
      else if (current() && !terminal) stopFallback = poll();
    }
  })();
  return () => { stopped = true; clearTimeout(deadline); controller.abort(); stopFallback?.(); };
}

function stopScrapePolling() { if (scrapeTimer) { scrapeTimer(); scrapeTimer = null; } }

function startScrapePolling(launched = false, scanTaskID = null, awaitingDiscovery = false) {
  stopScrapePolling();
  const gen = pageGen;
  let observedRunning = launched;
  const matchesScan = p => p.kind === 'scan_discovery' && p.scan_task_id === scanTaskID;
  if (launched) scrapeEls().announcement.textContent = '';
  scrapeTimer = observeScrapeProgress(p => {
    if (gen !== pageGen) return;
    if (scanTaskID && !matchesScan(p) && (awaitingDiscovery || p.kind === 'scan_discovery')) {
      // Unrelated work still blocks new writes, but its result is not this scan's progress.
      document.querySelector('#scrape-start').disabled = p.running || awaitingDiscovery;
      document.querySelector('#avatar-start').disabled = p.running || awaitingDiscovery;
      document.querySelector('#scrape-cancel').disabled = true;
      return;
    }
    renderScrapeProgress(p, !p.running && !!p.finished_at && observedRunning);
    observedRunning = p.running;
  }, delay => {
    if (gen !== pageGen) return;
    const el = scrapeEls();
    if (!el.panel) return;
    el.panel.hidden = false;
    document.querySelector('#scrape-start').disabled = true;
    document.querySelector('#avatar-start').disabled = true;
    document.querySelector('#scrape-cancel').disabled = true;
    el.title.textContent = '刮削状态未确认';
    el.fill.removeAttribute('value');
    el.detail.textContent = delay === null
      ? '进度读取受限，任务状态未确认。请检查登录或权限后重新进入此页。'
      : `进度暂不可用，任务状态未确认；${delay / 1000}秒后自动重试。`;
  }, p => awaitingDiscovery && !matchesScan(p));
}

/* ------------------------------------------------------------ 单条刮削预览 */
let scrapeState = null;

function closeScrapePreview() {
  scrapeState = null;
  overlayPop('#scrape-overlay');
}

// openScrapePreview 打开单条刮削预览：先取候选，再自动 inspect 推荐项。
// metatubeId 是详情里已保存的标记（{saved, canonical, valid}），只用于展示与回填草稿，
// 不参与自动搜索：首次预览仍由服务端按影片信息精准复用。
async function openScrapePreview(item, metatubeId) {
  const savedText = metatubeId.valid ? metatubeId.canonical : metatubeId.saved;
  const body = document.querySelector('#scrape-body');
  overlayPush('#scrape-overlay');
  body.innerHTML = `
    <form id="scrape-manual-search" class="panel">
      <div class="scrape-saved">
        <span>已保存 MetaTube ID</span>
        ${savedText
          ? `<code>${esc(savedText)}</code>${metatubeId.valid ? '' : '<span class="hint">格式无法解析，不能精准复用，也未回填</span>'}`
          : '<span class="hint">未设置</span>'}
      </div>
      <div class="field-grid">
        <label>标题 / 番号 / URL<input id="scrape-query" type="text" placeholder="输入番号或影片源链接" aria-describedby="scrape-search-help"></label>
        <label>MetaTubeId<input id="scrape-metatube-id" type="text" placeholder="源名称 或 Provider1:movie-id" value="${metatubeId.valid ? esc(metatubeId.canonical) : ''}" aria-describedby="scrape-search-help" autocapitalize="off" spellcheck="false"></label>
      </div>
      <p id="scrape-search-help" class="hint">番号可直接搜索；指定源时在 MetaTubeId 填源名称。精准识别填 源:ID（ID 是源网页中的固定 ID，不是番号）；源链接直接填左侧。两个输入框都是本次搜索草稿，与上方已保存值互不影响；搜索仅预览，不会写入文件。</p>
      <button type="submit" class="btn btn-accent">手动搜索</button>
      <button id="scrape-auto-search" type="button" class="btn">按影片信息搜索</button>
    </form>
    <div id="scrape-results" aria-live="polite"></div>`;
  const state = { movieId: item.id, preview: null, inspect: null, provider: '', id: '', inspectSeq: 0, searchSeq: 0 };
  scrapeState = state;
  body.querySelector('#scrape-manual-search').addEventListener('submit', event => {
    event.preventDefault();
    void searchScrapePreview(state, {
      q: body.querySelector('#scrape-query').value.trim(),
      metatube_id: body.querySelector('#scrape-metatube-id').value.trim()
    });
  });
  body.querySelector('#scrape-auto-search').addEventListener('click', () => { void searchScrapePreview(state); });
  await searchScrapePreview(state);
}

async function searchScrapePreview(state, manual = null) {
  if (scrapeState !== state || state.busy) return;
  state.selectedStills = [];
  const seq = ++state.searchSeq;
  ++state.inspectSeq; // 新搜索使旧候选的在途详情失效，避免写入错误的选择。
  state.preview = null;
  state.inspect = null;
  state.provider = '';
  state.id = '';
  state.update = undefined;
  state.position = undefined;
  const body = document.querySelector('#scrape-results');
  body.innerHTML = '<p class="hint" role="status">正在搜索候选…</p>';
  try {
    // 空白可选字段不发送；两个字段均空时仍保留 q=，让服务端明确报错而非自动搜索。
    const params = manual ? Object.fromEntries(Object.entries(manual).filter(([, value]) => value !== '')) : null;
    if (params && !Object.keys(params).length) params.q = '';
    const suffix = params ? '?' + new URLSearchParams(params).toString() : '';
    const preview = await api(`/items/${state.movieId}/scrape/preview${suffix}`);
    if (scrapeState !== state || seq !== state.searchSeq) return;
    state.preview = preview;
    if (!preview.candidates || !preview.candidates.length) {
      body.innerHTML = `<p class="hint" role="status">没有搜到候选（搜索词：${esc(preview.query || '—')}）。请修改上方搜索条件后重试。</p>`;
      return;
    }
    const pick = preview.candidates[preview.recommended >= 0 ? preview.recommended : 0];
    await loadScrapeInspect(pick.provider, pick.id, pick.update, pick.position);
  } catch (e) {
    if (scrapeState !== state || seq !== state.searchSeq) return;
    body.innerHTML = `<p class="hint" role="alert" style="color:var(--danger)">${esc(e.message)}</p>`;
  }
}

async function loadScrapeInspect(provider, id, update, position) {
  const state = scrapeState;
  if (!state || state.busy) return; // 浮层关闭或正在确认时不换候选
  // 同一会话内每次点击取号；只有最后一次点击的回包可以写状态与重绘。
  // 慢候选先发出、后返回时不得覆盖用户已经选中的新候选。
  const seq = ++state.inspectSeq;
  const body = document.querySelector('#scrape-results');
  body.innerHTML = '<p class="hint">正在读取详情…</p>';
  let inspect;
  try {
    inspect = await api(`/items/${state.movieId}/scrape/inspect`, {
      method: 'POST', body: JSON.stringify({ provider, id, update, position })
    });
  } catch (error) {
    if (scrapeState !== state || seq !== state.inspectSeq) return;
    // 保留已选详情和候选；首次自动 inspect 失败也提供明确的原位重试。
    if (state.inspect) renderScrapePreview();
    else body.innerHTML = '';
    body.insertAdjacentHTML('afterbegin', `<div role="alert"><p class="hint">读取详情失败：${esc(error.message)}</p><button id="scrape-inspect-retry" type="button" class="btn btn-sm">重试读取详情</button></div>`);
    body.querySelector('#scrape-inspect-retry').addEventListener('click', () => { void loadScrapeInspect(provider, id, update, position); });
    return;
  }
  if (scrapeState !== state || seq !== state.inspectSeq) return; // 已关闭、已换片或已被更新的点击取代
  state.selectedStills = [];
  state.inspect = inspect;
  state.provider = provider;
  state.id = id;
  state.update = update;
  state.position = position;
  renderScrapePreview();
}

// 确认写入期间锁定当前会话的输入；关闭入口仍可用，不意味着取消服务端写入。
function setScrapeBusy(state, busy) {
  state.busy = busy;
  if (busy) {
    state.disabledControls = [...document.querySelector('#scrape-body').querySelectorAll('input, button')]
      .filter(control => control.id !== 'scrape-cancel-btn').map(control => [control, control.disabled]);
    state.disabledControls.forEach(([control]) => { control.disabled = true; });
  } else {
    state.disabledControls.forEach(([control, disabled]) => { control.disabled = disabled; });
    state.disabledControls = null;
  }
  const confirm = document.querySelector('#scrape-results').querySelector('#scrape-confirm');
  confirm.disabled = busy;
  confirm.textContent = busy ? '正在写入…' : '确认写入';
}

function renderScrapePreview() {
  const gen = pageGen;
  const detailSession = detailGen;
  const body = document.querySelector('#scrape-results');
  const state = scrapeState;
  if (!state || !state.preview || !state.inspect) return;
  const preview = state.preview;
  const inspect = state.inspect;
  const selected = state.selectedStills ||= [];
  const version = new URLSearchParams((inspect.stills?.[0]?.preview || '').split('?')[1] || '').get('version');
  const selectable = /^[a-f0-9]{64}$/.test(version || '');

  const candidates = preview.candidates.map((item, index) => `
    <button class="scrape-candidate ${item.provider === state.provider && item.id === state.id ? 'is-active' : ''}"
            data-idx="${index}">
      ${item.thumb ? `<img src="${esc(item.thumb)}" alt="" loading="lazy">` : '<span class="noimg"></span>'}
      <span>
        <strong>${esc(item.title || '—')}</strong>
        <small>${esc([numberUnlessInTitle(item.title, item.number), item.provider, item.score ? '★ ' + item.score : '', item.exact ? '番号命中' : ''].filter(Boolean).join(' · '))}</small>
      </span>
    </button>`).join('');

  const diffRows = inspect.fields.map(field => `
    <div class="scrape-diff-row ${field.change ? 'is-change' : ''}">
      <dt>${esc(field.label)}</dt>
      <dd>${field.old ? `<span class="old">${esc(field.old)}</span> ` : ''}${field.next ? `<span class="next">${esc(field.next)}</span>` : '<span class="old">（不写入）</span>'}</dd>
    </div>`).join('');

  const images = (inspect.images || []).map(image => `
    <div class="scrape-image ${image.exists ? 'is-kept' : ''}">
      ${image.preview ? `<img src="${esc(image.preview)}" alt="" loading="lazy">` : '<span class="noimg"></span>'}
      <span>${esc(image.name)}${image.exists ? '（已存在，只补缺失时不覆盖）' : ''}</span>
    </div>`).join('');

  const stills = (inspect.stills || []).map(still => `
    <label class="scrape-still" for="scrape-still-${esc(still.index)}">
      <img src="${esc(still.preview)}" alt="" loading="lazy">
      <span class="scrape-still-caption"><input id="scrape-still-${esc(still.index)}" class="scrape-still-check" type="checkbox" data-index="${esc(still.index)}"${selected.includes(still.index) ? ' checked' : ''}${selectable ? '' : ' disabled'} aria-describedby="scrape-stills-help">
        <span>剧照 #${esc(still.index)} <strong id="scrape-still-order-${esc(still.index)}">${selected.includes(still.index) ? `→ fanart${selected.indexOf(still.index) + 1}.webp` : selected.length ? '不在自定义范围' : '默认下载全部'}</strong></span></span>
    </label>`).join('');

  body.innerHTML = `
    <div class="scrape-cols">
      <div>
        <p class="hint" style="margin:0 0 8px">候选 ${preview.candidates.length} 条 · 搜索词 <code>${esc(preview.query)}</code>${preview.expected ? ` · 预期番号 <code>${esc(preview.expected)}</code>` : ''}</p>
        <div class="scrape-candidates">${candidates}</div>
      </div>
      <div class="scrape-detail">
        <div class="scrape-detail-head">
          ${inspect.poster ? `<img src="${esc(inspect.poster)}" alt="" loading="lazy">` : ''}
          <div>
            <h3 style="margin:0 0 6px">${esc(inspect.title || '—')}</h3>
            <p class="hint" style="margin:0 0 8px">${esc([inspect.number, inspect.provider, inspect.release, inspect.runtime ? inspect.runtime + ' 分钟' : '', inspect.score ? '★ ' + inspect.score : ''].filter(Boolean).join(' · '))}</p>
            <p class="detail-plot">${esc(inspect.summary || '（无简介）')}</p>
          </div>
        </div>
        <div>
          <h3 class="scrape-h3">字段差异（预览只显示原文，翻译在确认后执行）</h3>
          <dl class="scrape-diff">${diffRows}</dl>
        </div>
        <div>
          <h3 class="scrape-h3">图片</h3>
          <div class="scrape-images">${images}</div>
        </div>
        <div>
          <div class="scrape-stills-toolbar"><h3 class="scrape-h3">剧照选择</h3><span id="scrape-stills-count" role="status" aria-live="polite">${selected.length ? `仅下载已选 ${selected.length} 张` : '默认下载全部剧照'}</span><button id="scrape-stills-clear" type="button" class="btn btn-sm"${selected.length ? '' : ' disabled'}>恢复默认全部下载</button><button id="scrape-inspect-reload" type="button" class="btn btn-sm">重新读取详情</button></div>
          <p id="scrape-stills-help" class="hint" style="margin:0 0 8px">默认下载上游全部剧照，无需勾选；勾选后仅下载所选，按勾选先后自动压缩为 WebP 并写入 extrafanart/fanart1.webp…，取消后顺序压紧，重新勾选排到末尾。清除自定义选择即恢复全部下载。这里只预览前 24 张，自定义选择限于这些预览，默认全部下载不受 24 张限制。预览与勾选不写文件，确认写入后才保存。只补缺失跳过已有目标，强制覆盖可替换；不会删除未涉及的旧尾图。实际下载遵循刮削图片下载设置，关闭图片下载时不下载剧照。</p>
          ${stills && !selectable ? '<p class="hint" role="alert">剧照版本不可用，请重新读取详情后选择。</p>' : ''}
          ${stills ? `<div class="scrape-stills">${stills}</div>` : '<p class="hint" style="margin:0">上游没有剧照</p>'}
        </div>
      </div>
    </div>
    <div class="scrape-foot">
      <label class="switch-lg"><input id="scrape-force" type="checkbox"${inspect.overwrite ? ' checked' : ''}> 强制覆盖（不勾选 = 只补缺失）</label>
      <button id="scrape-cancel-btn" class="btn">取消</button>
      <button id="scrape-confirm" class="btn btn-accent">确认写入</button>
    </div>`;

  const updateSelection = () => {
    body.querySelector('#scrape-stills-count').textContent = selected.length ? `仅下载已选 ${selected.length} 张` : '默认下载全部剧照';
    body.querySelector('#scrape-stills-clear').disabled = !selected.length;
    body.querySelectorAll('.scrape-still-check').forEach(input => {
      const index = Number(input.dataset.index), order = selected.indexOf(index);
      input.checked = order >= 0;
      body.querySelector(`#scrape-still-order-${index}`).textContent = order >= 0 ? `→ fanart${order + 1}.webp` : selected.length ? '不在自定义范围' : '默认下载全部';
    });
  };
  body.querySelectorAll('.scrape-still-check').forEach(input => input.addEventListener('change', () => {
    if (scrapeState !== state || state.inspect !== inspect || state.busy || !selectable) return;
    const index = Number(input.dataset.index), previous = selected.indexOf(index);
    if (previous >= 0) selected.splice(previous, 1);
    if (input.checked) selected.push(index);
    updateSelection();
  }));
  body.querySelector('#scrape-stills-clear').addEventListener('click', () => {
    if (scrapeState !== state || state.inspect !== inspect || state.busy) return;
    selected.length = 0;
    updateSelection();
  });
  body.querySelector('#scrape-inspect-reload').addEventListener('click', () => {
    if (scrapeState !== state || state.inspect !== inspect || state.busy) return;
    void loadScrapeInspect(state.provider, state.id, state.update, state.position);
  });
  body.querySelectorAll('.scrape-candidate').forEach(button => button.addEventListener('click', async () => {
    if (scrapeState !== state || state.inspect !== inspect || state.busy) return;
    const pick = preview.candidates[Number(button.dataset.idx)];
    try { await loadScrapeInspect(pick.provider, pick.id, pick.update, pick.position); }
    catch (e) { toast(e.message, 'error'); }
  }));
  body.querySelector('#scrape-cancel-btn').addEventListener('click', closeScrapePreview);
  body.querySelector('#scrape-confirm').addEventListener('click', async () => {
    const confirmBtn = body.querySelector('#scrape-confirm');
    if (gen !== pageGen || scrapeState !== state || state.inspect !== inspect || state.busy || confirmBtn.disabled) return;
    setScrapeBusy(state, true);
    try {
      const result = await api(`/items/${state.movieId}/scrape`, {
        method: 'POST',
        body: JSON.stringify({ provider: state.provider, id: state.id, overwrite: body.querySelector('#scrape-force').checked, update: state.update, position: state.position,
          ...(selected.length ? { stills: { version, indices: [...selected] } } : {}) })
      });
      if (gen !== pageGen || scrapeState !== state) return;
      if (result.auto_marks_error || result.refresh_error || result.warnings?.length) {
        // 已提交的结果替换整个搜索/确认区，不能通过旧操作再次写入。
        ++state.searchSeq;
        ++state.inspectSeq;
        state.preview = null;
        state.inspect = null;
        const resultBody = document.querySelector('#scrape-body');
        resultBody.innerHTML = `
          <section class="panel" role="status" aria-live="polite" aria-atomic="true" aria-labelledby="scrape-result-title">
            <h3 id="scrape-result-title">NFO 已保存，仍有事项需处理</h3>
            <p>已写入「${esc(result.title)}」（图片 ${esc(result.images)} 张）。不会自动重试写入。</p>
            ${result.auto_marks_error ? `<h4>标记归属需人工核对</h4><p>NFO 文件已保存，但自动标记归属未记录；请人工核对标签与归属记录，不要直接重新刮削。重扫不能恢复归属记录。</p><p class="hint">${esc(result.auto_marks_error)}</p>` : ''}
            ${result.refresh_error ? `<h4>索引需重扫</h4><p>NFO 文件已保存，但索引刷新失败；请在媒体库中手动重扫以更新索引，不必再次确认刮削。</p><p class="hint">${esc(result.refresh_error)}</p>` : ''}
            ${result.warnings?.length ? `<h4>图片警告</h4><ul>${result.warnings.map(warning => `<li>${esc(warning)}</li>`).join('')}</ul>` : ''}
          </section>
          <div class="scrape-foot"><button id="scrape-done" type="button" class="btn btn-accent">完成</button></div>`;
        const done = resultBody.querySelector('#scrape-done');
        done.addEventListener('click', closeScrapePreview);
        if (detailSession === detailGen) closeDetail();
        done.focus();
      } else {
        toast(`已写入「${result.title}」（图片 ${result.images} 张）`);
        closeScrapePreview();
        if (detailSession === detailGen) closeDetail();
      }
      refreshPage(pageItems, gen);
    } catch (e) {
      if (gen !== pageGen || scrapeState !== state) return;
      setScrapeBusy(state, false);
      toast(e.message, 'error');
      if (e.status === 409) {
        // 409 也可能是 NFO 写入门繁忙；没有专用 code，不能断言列表已变化。
        if (!body.querySelector('#scrape-conflict')) {
          body.insertAdjacentHTML('afterbegin', '<div id="scrape-conflict" role="alert"><p class="hint">确认未完成，未自动重试。若需核对剧照版本，请重新读取详情、重新选择后再确认；其他任务繁忙时请稍后操作。</p><button id="scrape-conflict-reload" type="button" class="btn">重新读取详情</button></div>');
          body.querySelector('#scrape-conflict-reload').addEventListener('click', () => {
            if (scrapeState !== state || state.inspect !== inspect || state.busy) return;
            void loadScrapeInspect(state.provider, state.id, state.update, state.position);
          });
        }
        body.querySelector('#scrape-conflict-reload').focus();
      }
    }
  });
}

/* ------------------------------------------------------------ 独立翻译 */
const TRANSLATE_HINT = '不重新刮削、不取图。标题来自 NFO originaltitle（缺失则跳过）；简介来自当前内容，可能已经是译文，请谨慎重复翻译。保留字段锁；失败保留原文。复用刮削设置中的翻译服务地址、密钥和目标语言，不受内嵌翻译字段开关影响。';
const translationObservers = new Set();
function stopTranslationPolling() {
  translationObservers.forEach(stop => stop());
  translationObservers.clear();
}
function translationFields(root) {
  const fields = ['title', 'plot'].filter(field => root.querySelector(`[data-translate-field="${field}"]`)?.checked);
  if (!fields.length) throw new Error('请至少选择标题或简介');
  return fields;
}
function translationPayload(scope, fields, limit = 0) {
  if (!fields.length || fields.some(field => !['title', 'plot'].includes(field))) throw new Error('翻译字段无效');
  if (!Number.isInteger(limit) || limit < 0 || limit > 100000) throw new Error('数量上限须为 0–100000 的整数');
  const body = { fields, limit };
  if (scope.movie_ids !== undefined) {
    const ids = [...new Set(scope.movie_ids.map(Number))];
    if (!ids.length || ids.length > 1000 || ids.some(id => !Number.isSafeInteger(id) || id <= 0)) throw new Error('请选择 1–1000 部影片');
    body.movie_ids = ids;
  } else if (scope.library_id) {
    const id = Number(scope.library_id);
    if (!Number.isSafeInteger(id) || id <= 0) throw new Error('媒体库无效');
    body.library_id = id;
  }
  return body;
}
function translationWidget(id) {
  return `<div id="${id}" class="translate-widget">
    <p class="hint">${esc(TRANSLATE_HINT)}</p>
    <div class="filters"><label class="check"><input type="checkbox" data-translate-field="title" checked> 翻译标题</label>
      <label class="check"><input type="checkbox" data-translate-field="plot"> 翻译简介（当前内容）</label>
      <button type="button" class="btn" data-translate-start>仅翻译</button>
      <button type="button" class="btn" data-translate-cancel disabled>取消本任务</button>
      <button type="button" class="btn" data-translate-refresh>重读状态</button></div>
    <p class="hint" data-translate-progress role="status">正在确认翻译状态…</p></div>`;
}
// 每个挂载点独立持有任务ID/身份/页面代次；离开仅停止观察，不假定后台已取消。
function mountTranslation(root, getScope, isScopeCurrent, onComplete = () => {}) {
  const gen = pageGen, identity = token;
  const current = () => gen === pageGen && token === identity && localStorage.getItem('emby_token') === identity && isScopeCurrent();
  const start = root.querySelector('[data-translate-start]');
  const cancel = root.querySelector('[data-translate-cancel]');
  const progress = root.querySelector('[data-translate-progress]');
  let stop = null, taskId = null, submitted = false, busy = false, cancelling = false, observedRunning = false;
  const halt = () => { stop?.(); stop = null; translationObservers.delete(halt); };
  const observe = () => {
    halt(); if (!current()) return;
    start.disabled = true; cancel.disabled = true;
    translationObservers.add(halt);
    stop = startProgressPolling('/translate/status' + (taskId ? '?task_id=' + encodeURIComponent(taskId) : ''), p => {
      if (!current()) { halt(); return; }
      if (taskId && String(p.task_id) !== String(taskId)) { halt(); observedRunning = false; start.disabled = true; cancel.disabled = true; progress.textContent = '任务状态已被替换，请重读状态；不会取消或刷新其它任务。'; return; }
      if (p.task_id) taskId = p.task_id;
      observedRunning = p.running;
      start.disabled = busy || p.running;
      cancel.disabled = cancelling || !p.running || !taskId;
      progress.textContent = `${p.running ? '翻译中' : p.cancelled ? '已取消' : p.finished_at ? '翻译结束' : '尚无任务'}${taskId ? ' · 任务 ' + taskId : ''} · ${p.done || 0}/${p.total || 0} · 成功 ${p.success || 0} · 失败 ${p.failed || 0} · 跳过 ${p.skipped || 0}${p.error ? ' · ' + p.error : ''}${p.index_refresh_failed ? ' · 索引刷新失败，请手动重读' : ''}${p.failures?.length ? ' · ' + p.failures.map(f => f.error || f.reason || JSON.stringify(f)).join('；') : ''}`;
      if (!p.running && submitted) {
        submitted = false;
        // nochange/skipped 也可能已修复索引；仅刷新本次原scope，不宣称每条成功。
        if (Number(p.done) > 0 || Number(p.success) > 0) onComplete(p);
      }
    }, (delay, error) => {
      if (!current()) { halt(); return; }
      start.disabled = true; cancel.disabled = true;
      progress.textContent = error.status === 404 ? '本任务快照已被更新任务替换。请重读状态；不会刷新或取消其它任务。' : delay === null ? '状态读取受限，请重新登录或核对权限；不会重放翻译。' : `状态未知：${error.message}。只重试读取，不自动重放翻译。`;
      if (error.status === 404) halt();
    });
  };
  start.addEventListener('click', async () => {
    if (!current() || busy || start.disabled) return;
    let body, label;
    try {
      const scope = getScope();
      body = translationPayload(scope, translationFields(root), Number(scope.limit || 0));
      label = body.movie_ids ? `所选 ${body.movie_ids.length} 部影片` : body.library_id ? `媒体库 ${body.library_id}` : '全部媒体库';
    } catch (error) { progress.textContent = error.message; return; }
    if (!confirm(`仅翻译${label}的${body.fields.map(f => f === 'title' ? '标题' : '简介').join('和')}，最多 ${body.limit || '不限'} 部。\n${TRANSLATE_HINT}\n确认开始？`)) return;
    halt(); busy = true; start.disabled = true; cancel.disabled = true;
    try {
      const result = await api('/translate/run', { method: 'POST', body: JSON.stringify(body) });
      if (!current()) return;
      if (!result?.task_id) throw new Error('服务器未提供任务ID，请重读状态核对，不要重复提交');
      taskId = result.task_id; submitted = true;
      progress.textContent = '翻译任务已接受，正在确认本次进度…';
    } catch (error) {
      if (!current()) return;
      taskId = null; submitted = false;
      progress.textContent = `提交结果需核对：${error.message}。不会自动重放。`;
    } finally { busy = false; if (current()) observe(); }
  });
  cancel.addEventListener('click', async () => {
    if (!current() || cancelling || cancel.disabled || !observedRunning || !taskId) return;
    const cancellingTask = taskId;
    cancelling = true; cancel.disabled = true;
    try {
      await api('/translate/cancel', { method: 'POST', body: JSON.stringify({ task_id: cancellingTask }) });
      if (!current() || taskId !== cancellingTask) return;
      progress.textContent = '已请求取消，等待后台确认；已成功翻译的内容保留。';
    } catch (error) { if (current()) progress.textContent = `取消未确认：${error.message}；不会取消更新的任务。`; }
    finally { cancelling = false; if (current()) observe(); }
  });
  root.querySelector('[data-translate-refresh]').addEventListener('click', () => {
    if (busy || cancelling || !current()) return;
    taskId = null; submitted = false; observe();
  });
  observe();
  return halt;
}
async function pageTranslate() {
  await pageScrape();
}

/* ------------------------------------------------------------ 计划任务 */
// 常用预设；表达式用标准 5 段（分 时 日 月 周），按服务器本地时区执行。
const CRON_PRESETS = [
  ['每小时', '0 * * * *'],
  ['每 6 小时', '0 */6 * * *'],
  ['每天 03:00', '0 3 * * *'],
  ['每周一 04:00', '0 4 * * 1'],
  ['每月 1 日 05:00', '0 5 1 * *']
];
const TASK_TYPE_TEXT = { scan: '扫描媒体库', reindex: '重建索引', probe: '媒体信息探测', translate: '独立翻译', sprites: '视频预览生成', video_sprites: '视频预览生成', scrape: '元数据刮削', scan_discovery: '新媒体自动刮削', scrape_avatars: '补演员头像', artwork_screenshot: '视频截图', artwork_provider: '上游图片获取' };
const RUN_STATUS_TEXT = { success: '成功', succeeded: '成功', failed: '失败', skipped: '跳过', running: '进行中', queued: '排队中', interrupted: '进程重启中断', cancelled: '已中止', canceled: '已中止', unknown: '状态未知' };

let scheduledFocus = null;
let scheduledWatchStop = null;
let scheduledRunningTimer = null;
let scheduledRender = 0;
// A run endpoint acknowledges dispatch only: suppress repeat submissions during the
// bounded observation window, including same-page redraws. Never infer completion.
const scheduledRunHolds = new Map();
let scheduledEditId = null; // 正在编辑的任务 id（null = 新建）

// 后端时间统一为 RFC3339（UTC），这里转成本地可读形式展示。
function fmtTime(value) {
  if (!value) return '—';
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString('zh-CN', { hour12: false });
}

function runBadge(status) {
  if (!status) return '<span class="hint" style="margin:0">—</span>';
  return `<span class="badge ${esc(status)}">${esc(RUN_STATUS_TEXT[status] || status)}</span>`;
}

// 计划任务运行态：Emby 的任务列表就地显示进度并提供取消；我们有独立取消
// 端点的领域（探测、刮削）可以从这一页停止，扫库/重建索引不支持中途停止，
// 翻译/雪碧图分别到各自页面停止。
// 领域取消端点：探测与刮削各自维护运行态，「停止」就是调用它们；扫库/重建索引没有停止语义。
const TASK_CANCEL_ENDPOINT = { probe: '/probe/media/cancel', scrape: '/scrape/cancel' };
const SCHEDULED_STOP = TASK_CANCEL_ENDPOINT;
const scheduledStopSupported = item => !!SCHEDULED_STOP[item.type];

function scheduledElapsed(startedAt) {
  const started = Date.parse(startedAt || '');
  if (Number.isNaN(started)) return '';
  const total = Math.max(0, Math.floor((Date.now() - started) / 1000));
  const m = Math.floor(total / 60), s = total % 60;
  return `已运行 ${m ? `${m} 分 ${String(s).padStart(2, '0')} 秒` : `${s} 秒`}`;
}

// Merge only on same-type edits: hidden supported settings (limit/overwrite)
// must survive a name/cron change. A type change starts a fresh parameter set.
function scheduledFormParams(kind, editing, stored, visible) {
  const params = editing && editing.type === kind ? { ...stored } : {};
  if (kind === 'cover_collection') delete params.library_id;
  else params.library_id = visible.library_id;
  if (kind === 'scan') {
    const mode = visible.mode ?? params.mode ?? 'incremental';
    if (!['full', 'incremental'].includes(mode)) throw new Error('请选择有效的扫描模式');
    params.mode = mode;
  }
  if (kind === 'probe') {
    params.probe_status_contract = 'explicit-v1';
    params.status = visible.status;
    params.only_missing = visible.only_missing;
  }
  if (kind === 'sprites') {
    if (!Number.isSafeInteger(visible.limit) || visible.limit < 0) throw new Error('雪碧图数量上限必须是非负整数');
    params.limit = visible.limit;
    params.overwrite = visible.overwrite === true;
    delete params.interval_seconds; // 采样密度只沿用各媒体库设置。
  }
  if (kind === 'translate') {
    params.fields = visible.fields;
    params.limit = visible.limit;
    delete params.movie_ids; // 计划任务不支持固定影片ID列表。
  }
  return params;
}


/* ---------------------------------------------------------------- 服务状态 */
// 服务快照拆分展示，仍从同一次读取聚合运行证据和启动配置。
async function renderServiceStatus(host, note, current) {
  note.textContent = '正在读取服务快照…';
  let data, service;
  try {
    [data, service] = await Promise.all([api('/diagnostics'), api('/settings')]);
  } catch (error) {
    if (current()) note.textContent = `服务快照读取失败${host.childElementCount ? ' · 保留上次数据' : ''}：${error.message || error}`;
    return;
  }
  if (!current()) return;
  const app = data.app || {}, store = data.store || {}, runtime = data.runtime || {};
  const probe = runtime.probe || {}, scrape = runtime.scrape || {};
  const cache = data.image_cache || {}, hook = data.webhook || {}, ff = data.ffprobe || {};
  const movies = store.movies || {}, schedTasks = store.scheduled_tasks || {};
  const running = value => value ? '<strong>运行中</strong>' : '空闲';
  const probeText = probe.running
    ? `${esc(probe.done || 0)} / ${esc(probe.total || 0)}，失败 ${esc(probe.failed || 0)}`
    : '空闲';
  const scrapeText = scrape.running
    ? `${esc(scrape.kind || '')} ${esc(scrape.done || 0)} / ${esc(scrape.total || 0)}，失败 ${esc(scrape.failed || 0)}`
    : '空闲';
  const groups = [
    ['程序与环境', [
      ['程序版本', `<span class="mono">${esc(app.version || '—')}</span>`],
      ['启动时间 / 已运行', `${esc(fmtTime(app.started_at))} · ${esc(fmtDuration(app.uptime_seconds || 0))}`]
    ], [
      ['提交号', `<span class="mono">${esc(app.commit || '—')}</span>`],
      ['构建时间', `<span class="mono">${esc(app.build_time || '')}</span>`],
      ['运行环境', `<span class="mono">${esc(app.go_version || '')} · ${esc(app.os || '')}/${esc(app.arch || '')}</span>`]
    ]],
    ['存储与缓存', [
      ['数据库', `${esc(fmtSize(store.size_bytes || 0))} · schema ${esc(store.schema_version ?? '—')}`],
      ['缓存后端', `${esc(service.cache || '—')}${service.redis_addr ? ` · <span class="mono">${esc(service.redis_addr)}/${esc(service.redis_db)}</span>` : ''} · Redis ${service.redis_online ? '在线' : '离线'}`],
      ['缩略图磁盘缓存', cache.enabled ? `${esc(cache.files || 0)} 个文件 · ${esc(fmtSize(cache.bytes || 0))} / 上限 ${esc(fmtSize(cache.max_bytes || 0))}` : '未启用']
    ], [
      ['数据库路径', `<span class="mono">${esc(store.path || service.db_path || '—')}</span>`],
      ['影片', `可播放 ${esc(movies.success || 0)} · 待探测 ${esc(movies.pending || 0)} · 手动 ${esc(movies.manual || 0)}`],
      ['媒体库 / 任务摘要', `${esc(store.libraries ?? 0)} 个库 · ${esc(store.task_records || 0)} 条任务摘要（最多保留 500 条）`]
    ]],
    ['后台作业', [
      ['扫描', running(runtime.scan_running)],
      ['媒体探测', probeText],
      ['刮削', scrapeText],
      ['计划任务', `${esc(schedTasks.enabled || 0)} 启用 / ${esc(schedTasks.total || 0)} 总数`]
    ], [
      ['特征回填', service.features_backfill ? `${esc(service.features_backfill.done || 0)} / ${esc(service.features_backfill.total || 0)}` : '无需回填']
    ]],
    ['服务配置', [
      ['监听地址', `<span class="mono">${esc(service.listen || '—')}</span>`],
      ['Webhook', `${esc(hook.enabled_targets || 0)} 启用 / ${esc(hook.targets || 0)} 个目标${hook.multi_target ? ' · 多目标配置' : ' · 旧单目标兼容'}`]
    ], [
      ['登录会话有效期', service.session_ttl_days > 0 ? `${esc(service.session_ttl_days)} 天（使用中自动续期）` : '永不过期'],
      ['调试模式', service.debug ? '开启（请求日志含原始 URL）' : '关闭'],
      ['ffprobe', `<span class="mono">${esc(ff.path || '未配置')}${ff.error ? ` <span class="sub">${esc(ff.error)}</span>` : ''}</span>`]
    ]]
  ];
  const fields = rows => `<dl class="dash-fields">${rows.map(([label, value]) => `<div><dt>${esc(label)}</dt><dd>${value}</dd></div>`).join('')}</dl>`;
  const cards = groups.map(([title, summary, details]) => `
    <section class="dash-card dash-service-card" aria-label="${esc(title)}">
      <h3>${esc(title)}</h3>
      ${fields(summary)}
      <details class="dash-disclosure"><summary>更多${esc(title)}信息</summary>${fields(details)}</details>
    </section>`);
  host.innerHTML = `<div class="dash-service-stack" role="group" aria-label="基础环境">${cards.slice(0, 2).join('')}</div><div class="dash-service-stack" role="group" aria-label="作业与服务">${cards.slice(2).join('')}</div>`;
  note.textContent = `只读快照 · 生成于 ${fmtTime(data.generated_at)}`;
}

async function pageScheduled() {
  scheduledWatchStop?.(); scheduledWatchStop = null;
  clearInterval(scheduledRunningTimer); scheduledRunningTimer = null;
  const render = ++scheduledRender;
  const gen = pageGen, identity = token;
  const [data, libs] = await Promise.all([api('/scheduled'), api('/libraries')]);
  if (gen !== pageGen) return; // 等待期间切走了页面，这次结果作废
  if (render !== scheduledRender) return;
  const items = data.items || [];
  const types = data.types || {};
  const libraries = libs.items || [];
  const editing = scheduledEditId ? items.find(item => item.id === scheduledEditId) : null;
  const newScan = !editing && new URLSearchParams(location.search).get('new') === 'scan' && Object.hasOwn(types, 'scan');
  // 编辑时回填参数；参数在库里是 JSON 文本。
  let params = {}, paramsReadable = true;
  if (editing) {
    try {
      params = JSON.parse(editing.params || '{}');
      if (!params || typeof params !== 'object' || Array.isArray(params)) throw new Error('invalid params');
    } catch { params = {}; paramsReadable = false; }
  }

  const libOptions = libraries.map(lib => `<option value="${esc(lib.Id)}">${esc(lib.Name)}</option>`).join('');
  // 已配置任务支持「表格 / 卡片」两种视图：Emby 的计划任务页是卡片式，表格保留给需要横向对比的场景。
  // 运行态与停止按钮在两套标记里共用同一组 data-* 锚点，applyScheduledState 不用区分视图。
  const scheduledLayout = localStorage.getItem('emby_scheduled_layout') === 'card' ? 'card' : 'table';
  const typeName = item => esc(types[item.type] || TASK_TYPE_TEXT[item.type] || item.type || '未知任务');
  const latestTasks = new Map(items.map(item => [String(item.id), item]));
  const active = item => item.waiting || item.running;
  const runTitle = item => item.waiting ? '任务正在排队' : item.running ? '任务正在执行' : '立即执行一次';
  const scheduledBadge = item => item.waiting ? '<span class="badge pending">等待执行</span>' : runBadge(item.running ? 'running' : item.last_status);
  const scheduledNote = item => item.waiting
    ? `队列第 ${item.queue_position} 位 · 轮到后自动执行\n当前占用：${item.waiting_for}`
    : `${fmtTime(item.last_run_at)}${item.last_message ? ' · ' + item.last_message : ''}`;
  const scheduledState = item => `<span data-scheduled-state="${esc(item.id)}">${scheduledBadge(item)}</span>
              <small class="hint mono" data-scheduled-elapsed="${esc(item.id)}"${item.running && item.started_at ? ` data-started="${esc(item.started_at)}"` : ' hidden'}></small>
              <small class="hint" style="margin:2px 0 0;display:block" data-scheduled-last="${esc(item.id)}">${esc(scheduledNote(item))}</small>`;
  const scheduledToggle = item => `<label class="switch"><input type="checkbox" role="switch" data-role="toggle" data-id="${esc(item.id)}" aria-label="启用计划任务：${esc(item.name || types[item.type] || TASK_TYPE_TEXT[item.type] || item.type || '未知任务')}"${item.enabled ? ' checked' : ''}${item.waiting ? ' disabled' : ''}></label>`;
  const scheduledActions = item => `<div class="row-actions">
              <button class="btn btn-sm" data-role="run" data-id="${esc(item.id)}" title="${runTitle(item)}"${active(item) ? ' disabled' : ''}>${icon('play')}<span>执行</span></button>
              <button class="btn btn-sm" data-role="stop" data-id="${esc(item.id)}" title="${scheduledStopSupported(item) ? '停止本次执行' : '该任务类型不支持中途停止'}"${item.running && scheduledStopSupported(item) ? '' : ' hidden'}>${icon('x')}<span>停止</span></button>
              <details class="scheduled-actions-more disclosure"><summary data-scheduled-manage="${esc(item.id)}" aria-label="管理任务：${esc(item.name)}">管理</summary>
                <div class="row-actions"><button class="btn btn-sm" data-role="edit" data-id="${esc(item.id)}"${item.waiting ? ' disabled' : ''}>编辑</button>
                <button class="btn btn-sm btn-danger" data-role="del" data-id="${esc(item.id)}"${item.waiting ? ' disabled' : ''}>删除</button></div>
              </details>
            </div>`;
  const scheduledRow = item => `<tr>
            <td data-label="名称"><strong class="title">${esc(item.name)}</strong></td>
            <td data-label="类型"><span class="protocol">${typeName(item)}</span></td>
            <td data-label="表达式" class="mono">${esc(item.cron)}</td>
            <td data-label="下次执行" class="mono">${esc(item.enabled ? fmtTime(item.next_run) : '已禁用')}</td>
            <td data-label="执行状态" data-scheduled-result="${esc(item.id)}">${scheduledState(item)}</td>
            <td data-label="启用">${scheduledToggle(item)}</td>
            <td data-label="操作">${scheduledActions(item)}</td>
          </tr>`;
  const scheduledCard = item => `<article class="sched-card">
            <div class="sched-card-head"><strong class="title">${esc(item.name)}</strong><span class="protocol">${typeName(item)}</span>${scheduledToggle(item)}</div>
            <div class="sched-card-meta"><span class="mono">${esc(item.cron)}</span><span class="mono">下次：${esc(item.enabled ? fmtTime(item.next_run) : '已禁用')}</span></div>
            <div class="sched-card-state" data-scheduled-result="${esc(item.id)}">${scheduledState(item)}</div>
            ${scheduledActions(item)}
          </article>`;
  const scheduledList = scheduledLayout === 'card'
    ? `<div class="sched-cards">${items.map(scheduledCard).join('')}</div>`
    : `<div class="table-wrap scheduled-table" tabindex="0" role="region" aria-label="已配置任务"><table>
          <caption class="sr-only">已配置任务</caption>
          <thead><tr><th scope="col">名称</th><th scope="col">类型</th><th scope="col">表达式</th><th scope="col">下次执行</th><th scope="col">执行状态</th><th scope="col">启用</th><th scope="col" style="text-align:right">操作</th></tr></thead>
          <tbody>${items.map(scheduledRow).join('')}</tbody>
        </table></div>`;
  content.innerHTML = `
    <section class="panel">
      <div class="panel-head"><h2>已配置任务</h2>
        <div class="panel-actions"><select id="sched-layout" aria-label="布局"><option value="table"${scheduledLayout === 'table' ? ' selected' : ''}>表格</option><option value="card"${scheduledLayout === 'card' ? ' selected' : ''}>卡片</option></select><button id="sched-refresh" class="btn btn-sm">${icon('refresh')}<span>刷新</span></button></div>
      </div>
      ${items.length ? scheduledList : empty('还没有计划任务', '展开下方“新建计划任务”配置；立即执行已有任务无需新建。')}
    </section>


    <details class="panel disclosure" id="scheduled-editor"${editing || newScan ? ' open' : ''}>
      <summary class="disclosure-summary">${editing ? '编辑计划任务' : '新建计划任务'}</summary>
      <div class="disclosure-body">
      <div class="panel-head">
        <h2>${editing ? '编辑计划任务' : '新建计划任务'}</h2>
        ${editing ? '<div class="panel-actions"><button id="sched-cancel" class="btn btn-sm">取消编辑</button></div>' : ''}
      </div>
      <p class="hint" style="margin:0 0 14px">启用后到点自动执行；也可取消“保存后参与调度”，仅保存配置后点击“执行”手动运行。新建独立翻译默认不启用自动调度。同一任务排队或运行期间不会重复执行。</p>
      <form id="sched-form">
        <p class="hint" id="sched-edit-note"${editing?.waiting ? '' : ' hidden'}>任务正在排队，暂时不能修改配置。</p>
        <fieldset class="field-grid"${editing?.waiting ? ' disabled' : ''}>
        <div class="field"><label for="s-name">名称 *</label>
          <input id="s-name" placeholder="如 夜间扫库" required value="${esc(editing ? editing.name : '')}"></div>
        <div class="field"><label for="s-type">任务类型 *</label>
          <select id="s-type">${Object.entries(types).map(([key, text]) =>
            `<option value="${esc(key)}"${(editing?.type || (newScan ? 'scan' : '')) === key ? ' selected' : ''}>${esc(text)}</option>`).join('')}</select></div>
        <div class="field"><label for="s-cron">cron 表达式 *</label>
          <input id="s-cron" class="mono" placeholder="0 3 * * *" required value="${esc(editing ? editing.cron : '')}"></div>
        <div class="field" data-show="library"><label for="s-lib">媒体库</label>
          <select id="s-lib"><option value="0">全部媒体库</option>${libOptions}</select></div>
        <div class="field" data-show="scan"><label for="s-scan-mode">扫描模式</label>
          <select id="s-scan-mode"><option value="incremental">增量扫描（只重建变化组）</option><option value="full">全量扫描（重建全部分组）</option></select>
          <p class="hint">两种模式都会完整枚举目录。未指定模式时使用增量扫描；重建索引不使用此参数。</p></div>
        <div class="field" data-show="probe"><label for="s-status">影片状态</label>
          <select id="s-status">
            <option value="success">可播放</option>
            <option value="manual">手动录入</option>
            <option value="all">全部已有 NFO 的影片</option>
          </select></div>
        <div class="field" data-show="probe"><label>探测范围</label>
          <label class="check"><input id="s-only-missing" type="checkbox"> 仅未探测的条目</label></div>
        <div class="field full" data-show="translate"><label>翻译字段</label>
          <label class="check"><input id="s-translate-title" type="checkbox" checked> 标题（NFO originaltitle，缺失跳过）</label>
          <label class="check"><input id="s-translate-plot" type="checkbox"> 简介（当前内容，可能已翻译）</label>
          <p class="hint">${esc(TRANSLATE_HINT)}</p></div>
        <div class="field" data-show="translate"><label for="s-translate-limit">数量上限（0 为不限）</label><input id="s-translate-limit" type="number" min="0" max="100000" step="1" value="0"></div>
        <div class="field" data-show="sprites"><label for="s-sprites-limit">雪碧图数量上限（0 为不限）</label><input id="s-sprites-limit" type="number" min="0" max="1000000" step="1" value="0"></div>
        <div class="field" data-show="sprites"><label class="check"><input id="s-sprites-overwrite" type="checkbox"> 覆盖已有视频预览</label><p class="hint">默认只补缺失预览。采样密度沿用各媒体库的预览设置；不会修改封面或元数据。</p></div>
        <div class="field"><label>启用</label>
          <label class="check"><input id="s-enabled" type="checkbox"${!editing || editing.enabled ? ' checked' : ''}> 保存后参与调度</label></div>
        <div class="field full"><label>常用预设</label>
          <div class="preset-row">${CRON_PRESETS.map(([text, expr]) =>
            `<button type="button" class="btn btn-sm preset" data-cron="${esc(expr)}">${esc(text)}</button>`).join('')}</div></div>
        <p class="hint full" id="s-preview" style="grid-column:1/-1">标准 5 段（分 时 日 月 周）或 @daily/@hourly 等描述符；按服务器本地时区执行，浏览器时区只影响展示；留空无法保存。</p>
        <div class="form-foot" style="grid-column:1/-1">
          ${paramsReadable ? '' : '<p role="alert">原任务参数无法读取，已禁止保存。请先由管理员核对配置，不会用空参数覆盖。</p>'}
          ${editing && !editing.config_etag ? '<p role="alert">服务器未提供配置校验令牌，已禁止覆盖保存。请更新服务后刷新。</p>' : ''}
          <p id="sched-conflict" role="alert" hidden></p>
          <button id="sched-submit" class="btn btn-accent" type="submit"${paramsReadable && (!editing || editing.config_etag) ? '' : ' disabled'}>${icon('plus')}<span>${editing ? '保存修改' : '新建任务'}</span></button>
        </div>
      </fieldset></form>
    </div></details>

    <p id="scheduled-observation" role="status" aria-live="polite"></p>`;

  const typeEl = document.querySelector('#s-type');
  const cronEl = document.querySelector('#s-cron');
  const preview = document.querySelector('#s-preview');

  // 按任务类型显示相关参数：重建索引不需要参数，探测才有状态/范围。
  function syncParams() {
    const kind = typeEl.value;
    document.querySelectorAll('[data-show="library"]').forEach(el => { el.hidden = kind === 'reindex' || kind === 'cover_collection'; });
    document.querySelectorAll('[data-show="scan"]').forEach(el => { el.hidden = kind !== 'scan'; });
    document.querySelectorAll('[data-show="probe"]').forEach(el => { el.hidden = kind !== 'probe'; });
    document.querySelectorAll('[data-show="translate"]').forEach(el => { el.hidden = kind !== 'translate'; });
    document.querySelectorAll('[data-show="sprites"]').forEach(el => { el.hidden = kind !== 'sprites'; });
    if (!editing && ['translate', 'sprites'].includes(kind)) document.querySelector('#s-enabled').checked = false;
  }

  // 即时校验表达式并预览后续执行时间（后端解析，与调度用同一套规则）。
  // cronSeq 实现 latest-wins：慢请求返回时若表达式已变，旧结果作废，不覆盖新预览。
  let cronSeq = 0;
  const checkCron = debounce(async () => {
    const expr = cronEl.value.trim();
    const seq = ++cronSeq;
    if (!expr) { preview.textContent = '请输入 cron 表达式。'; preview.style.color = ''; return; }
    try {
      const result = await api('/scheduled/validate', { method: 'POST', body: JSON.stringify({ cron: expr }) });
      if (seq !== cronSeq || cronEl.value.trim() !== expr) return;
      if (!result.valid) { preview.textContent = '表达式非法：' + result.error; preview.style.color = 'var(--danger)'; return; }
      preview.textContent = `接下来执行（服务器时区 ${result.time_zone || '本地'}）：` + (result.next_runs || []).map(fmtTime).join(' · ');
      preview.style.color = '';
    } catch (e) {
      if (seq !== cronSeq || cronEl.value.trim() !== expr) return;
      preview.textContent = e.message; preview.style.color = 'var(--danger)';
    }
  }, 300);

  // 回填编辑中的参数。
  if (editing) {
    document.querySelector('#s-lib').value = String(params.library_id || 0);
    // Legacy omitted/null/empty status means success, never infer all.
    document.querySelector('#s-status').value = params.status || 'success';
    document.querySelector('#s-only-missing').checked = params.only_missing !== false;
  } else {
    document.querySelector('#s-only-missing').checked = true;
  }
  if (editing?.type === 'scan') {
    document.querySelector('#s-scan-mode').value = params.mode === undefined ? 'incremental' : params.mode;
    if (!['full', 'incremental'].includes(params.mode === undefined ? 'incremental' : params.mode)) {
      paramsReadable = false;
      document.querySelector('#sched-submit').disabled = true;
      const warning = document.querySelector('#sched-conflict');
      warning.hidden = false; warning.textContent = '扫描模式参数无法读取，禁止用默认值覆盖。请核对原配置。';
    }
  }
  if (editing?.type === 'sprites') {
    const limit = params.limit ?? 0, overwrite = params.overwrite ?? false;
    document.querySelector('#s-sprites-limit').value = String(limit);
    document.querySelector('#s-sprites-overwrite').checked = overwrite === true;
    if (!Number.isSafeInteger(limit) || limit < 0 || typeof overwrite !== 'boolean') {
      paramsReadable = false; document.querySelector('#sched-submit').disabled = true;
      const warning = document.querySelector('#sched-conflict');
      warning.hidden = false; warning.textContent = '雪碧图参数无法读取，禁止用默认值覆盖。请核对原配置。';
    }
  }
  if (editing?.type === 'translate') {
    const fields = params.fields === undefined ? ['title'] : params.fields;
    if (!Array.isArray(fields) || !fields.length || fields.some(field => !['title', 'plot'].includes(field))) paramsReadable = false;
    document.querySelector('#s-translate-title').checked = Array.isArray(fields) && fields.includes('title');
    document.querySelector('#s-translate-plot').checked = Array.isArray(fields) && fields.includes('plot');
    document.querySelector('#s-translate-limit').value = String(params.limit ?? 0);
    if (!paramsReadable) {
      document.querySelector('#sched-submit').disabled = true;
      const warning = document.querySelector('#sched-conflict');
      warning.hidden = false; warning.textContent = '翻译字段参数无法读取，禁止用默认值覆盖。请核对原配置。';
    }
  }
  syncParams();
  if (editing) checkCron();

  typeEl.addEventListener('change', syncParams);
  cronEl.addEventListener('input', checkCron);
  document.querySelectorAll('.preset').forEach(button => button.addEventListener('click', () => {
    cronEl.value = button.dataset.cron;
    checkCron();
  }));
  if (scheduledFocus) {
    document.querySelector(scheduledFocus)?.focus(); scheduledFocus = null;
  }
  if (document.querySelector('#sched-cancel')) {
    document.querySelector('#sched-cancel').addEventListener('click', () => { scheduledFocus = `[data-scheduled-manage="${editing.id}"]`; scheduledEditId = null; refreshPage(pageScheduled, gen); });
  }
  document.querySelector('#sched-refresh').addEventListener('click', pageScheduled);
  document.querySelector('#sched-layout').addEventListener('change', event => {
    localStorage.setItem('emby_scheduled_layout', event.target.value === 'card' ? 'card' : 'table');
    scheduledFocus = '#sched-layout';
    refreshPage(pageScheduled, gen);
  });

  document.querySelector('#sched-form').addEventListener('submit', async event => {
    event.preventDefault();
    // 单次提交：按钮在请求期间保持 disabled，重复提交（含双击/回车连发）直接忽略。
    const submit = document.querySelector('#sched-submit');
    if (submit.disabled) return;
    if (!paramsReadable) { toast('原任务参数无法读取，请先核对配置', 'error'); return; }
    if (editing && !editing.config_etag) { toast('缺少配置校验令牌，请更新服务后刷新', 'error'); return; }
    const conflict = document.querySelector('#sched-conflict');
    if (conflict && conflict.hidden === false) return;
    const kind = typeEl.value;
    const libraryValue = document.querySelector('#s-lib').value;
    if (kind !== 'reindex' && libraryValue === '') { toast('原媒体库不可用，请明确选择媒体库', 'error'); return; }
    let translateParams = {};
    if (kind === 'translate') {
      const fields = [];
      if (document.querySelector('#s-translate-title').checked) fields.push('title');
      if (document.querySelector('#s-translate-plot').checked) fields.push('plot');
      try { translateParams = translationPayload({ library_id: Number(libraryValue) }, fields, Number(document.querySelector('#s-translate-limit').value)); }
      catch (error) { toast(error.message, 'error'); return; }
    }
    if (kind === 'scan' && !['full', 'incremental'].includes(document.querySelector('#s-scan-mode').value)) {
      toast('请选择有效的扫描模式', 'error'); return;
    }
    const spritesLimit = kind === 'sprites' ? Number(document.querySelector('#s-sprites-limit').value) : 0;
    if (kind === 'sprites' && (!Number.isSafeInteger(spritesLimit) || spritesLimit < 0 || spritesLimit > 1000000 || !document.querySelector('#s-sprites-limit').value.trim())) {
      toast('雪碧图数量上限必须是 0–1000000 的整数', 'error'); return;
    }
    const taskParams = scheduledFormParams(kind, editing, params, {
      ...(kind === 'sprites' ? { limit: spritesLimit, overwrite: document.querySelector('#s-sprites-overwrite').checked } : {}),
      library_id: Number(libraryValue) || 0,
      mode: kind === 'scan' ? document.querySelector('#s-scan-mode').value : undefined,
      status: document.querySelector('#s-status').value,
      only_missing: document.querySelector('#s-only-missing').checked,
      ...translateParams
    });
    const body = {
      name: document.querySelector('#s-name').value.trim(),
      type: kind,
      cron: cronEl.value.trim(),
      enabled: document.querySelector('#s-enabled').checked,
      params: taskParams
    };
    submit.disabled = true;
    try {
      if (editing) {
        await api('/scheduled/' + editing.id, { method: 'PATCH', headers: { 'If-Match': editing.config_etag }, body: JSON.stringify(body) });
        if (gen !== pageGen || render !== scheduledRender || token !== identity || localStorage.getItem('emby_token') !== identity) return;
        toast('计划任务已保存');
        scheduledEditId = null;
      } else {
        await api('/scheduled', { method: 'POST', body: JSON.stringify(body) });
        if (gen !== pageGen || render !== scheduledRender || token !== identity || localStorage.getItem('emby_token') !== identity) return;
        toast(`计划任务「${body.name}」已创建`);
      }
      scheduledFocus = editing ? `[data-scheduled-manage="${editing.id}"]` : '#scheduled-editor > summary';
      refreshPage(pageScheduled, gen);
    } catch (e) {
      if (gen !== pageGen || render !== scheduledRender || token !== identity || localStorage.getItem('emby_token') !== identity) return;
      toast(e.message, 'error');
      if (e.status === 412) {
        if (conflict) { conflict.hidden = false; conflict.textContent = '配置已被其他操作修改。当前输入未保存，请先复制需要保留的内容，再刷新核对；不会自动覆盖。'; }
        submit.disabled = true;
      } else { submit.disabled = false; }
    }
  });

  document.querySelectorAll('[data-role]').forEach(el => {
    const id = el.dataset.id;
    const role = el.dataset.role;
    if (role === 'toggle') {
      el.addEventListener('change', async () => {
        const focused = document.activeElement === el;
        el.disabled = true; el.setAttribute('aria-busy', 'true');
        let failure = null;
        try { await api(`/scheduled/${id}/toggle`, { method: 'POST' }); }
        catch (e) { failure = e; }
        if (gen !== pageGen || render !== scheduledRender || token !== identity || localStorage.getItem('emby_token') !== identity) return;
        const restoreFocus = focused && (document.activeElement === document.body || document.activeElement === el);
        el.disabled = !!latestTasks.get(id)?.waiting; el.removeAttribute('aria-busy');
        if (failure) { toast(failure.message, 'error'); if (editing) el.checked = !el.checked; }
        else toast(editing ? '状态已更新，当前编辑输入保持；时间信息请保存或取消编辑后刷新' : '状态已更新');
        if (!editing) {
          if (restoreFocus) scheduledFocus = `[data-role="toggle"][data-id="${id}"]`;
          refreshPage(pageScheduled, gen);
        } else if (restoreFocus) el.focus();
      });
    } else if (role === 'run') {
      const holdKey = `${identity}:${id}`;
      const held = () => (scheduledRunHolds.get(holdKey) || 0) > Date.now();
      const release = () => {
        if (held()) return;
        scheduledRunHolds.delete(holdKey);
        if (el.isConnected) el.disabled = !!active(latestTasks.get(id));
      };
      if (held()) {
        el.disabled = true;
        // A redraw during the POST must not unlock its replacement button.
        const unlock = () => {
          if (!el.isConnected || gen !== pageGen || render !== scheduledRender) return;
          if (held()) setTimeout(unlock, 1000); else release();
        };
        setTimeout(unlock, 1000);
      }
      el.addEventListener('click', async () => {
        if (el.disabled || held()) return;
        const task = latestTasks.get(id);
        if (task?.type === 'translate') {
          let p;
          try {
            p = JSON.parse(task.params || '{}');
            if (!p || typeof p !== 'object' || Array.isArray(p)) throw new Error('invalid params');
            translationPayload({ library_id: p.library_id }, p.fields === undefined ? ['title'] : p.fields, p.limit ?? 0);
          } catch { toast('翻译计划参数无法确认，请先编辑核对', 'error'); return; }
          const range = p.library_id ? `媒体库 ${p.library_id}` : '全部媒体库';
          if (!confirm(`手动执行翻译计划「${task.name}」：${range}，字段 ${(p.fields || ['title']).join('/')}，数量 ${p.limit || '不限'}。\n${TRANSLATE_HINT}\n本次执行不改变自动调度开关。确认？`)) return;
        }
        el.disabled = true;
        scheduledRunHolds.set(holdKey, Infinity);
        try {
          await api(`/scheduled/${id}/run`, { method: 'POST' });
          scheduledRunHolds.set(holdKey, Date.now() + 30000);
          setTimeout(release, 30001);
          if (gen !== pageGen || render !== scheduledRender || token !== identity || localStorage.getItem('emby_token') !== identity) return;
          const status = document.querySelector('#scheduled-observation');
          status.textContent = '执行请求已接受，不等于执行成功。正在观察最新记录（最多 30 秒）；接口没有返回执行 ID，不能确认记录与本次请求的关联。';
          scheduledWatchStop?.();
          let stopped = false, timer = null, attempts = 0;
          const controller = new AbortController();
          const deadline = setTimeout(() => {
            if (current()) status.textContent = '请求已接受；30 秒观察已结束。以上为最新记录，不保证属于本次执行；请手动刷新，独立翻译详情请到翻译页查看。';
            scheduledWatchStop?.();
          }, 30000);
          const stop = () => {
            stopped = true; clearTimeout(timer); clearTimeout(deadline); controller.abort();
            if (scheduledWatchStop === stop) scheduledWatchStop = null;
          };
          scheduledWatchStop = stop;
          const current = () => !stopped && gen === pageGen && render === scheduledRender && token === identity && localStorage.getItem('emby_token') === identity && status.isConnected;
          const observe = async () => {
            if (!current()) return;
            attempts++;
            try {
              if (!current()) return;
              const latest = await api('/scheduled', { signal: controller.signal });
              if (!current()) return;
              const result = latest.items?.find(item => String(item.id) === String(id));
              if (result) {
                applyScheduledState(result);
                if (active(result)) {
                  status.textContent = '执行请求已接受，列表将自动更新。';
                  stop();
                  startRunningWatch();
                  return;
                }
              }
            } catch (error) {
              if (!current()) return;
              status.textContent = `请求已接受；观察读取失败：${error.message}。不是执行失败，可手动刷新记录。`;
              scheduledWatchStop?.(); return;
            }
            if (!current()) return;
            if (attempts < 7) timer = setTimeout(observe, 5000);
            else status.textContent = '请求已接受；30 秒观察已结束。以上为最新记录，不保证属于本次执行；请手动刷新，独立翻译详情请到翻译页查看。';
          };
          void observe();
          toast('执行请求已接受；尚未确认成功');
        }
        catch (e) {
          if (e.status >= 400 && e.status < 500) scheduledRunHolds.delete(holdKey);
          else { scheduledRunHolds.set(holdKey, Date.now() + 30000); setTimeout(release, 30001); }
          if (gen === pageGen && render === scheduledRender && token === identity && localStorage.getItem('emby_token') === identity) {
            toast(e.message, 'error');
            const status = document.querySelector('#scheduled-observation');
            if (status) status.textContent = e.status >= 400 && e.status < 500 ? '执行请求未被接受，请核对错误后重试。' : '执行请求结果未知；不会自动重发。请刷新记录核对，30 秒内禁止重复触发。';
          }
        }
        finally { release(); }
      });
    } else if (role === 'edit') {
      el.addEventListener('click', () => { scheduledFocus = '#s-name'; scheduledEditId = Number(id); refreshPage(pageScheduled, gen); });
    } else if (role === 'del') {
      el.addEventListener('click', async () => {
        if (!confirm('删除该计划任务？已产生的影片数据不受影响。')) return;
        try {
          await api('/scheduled/' + id, { method: 'DELETE' });
          toast('计划任务已删除');
          if (gen !== pageGen) return;
          if (editing) {
            el.closest('tr')?.remove();
            if (editing.id === Number(id)) {
              const panel = document.querySelector('#sched-conflict');
              panel.hidden = false; panel.textContent = '此任务已删除。当前输入未保存，请先复制需要保留的内容，再刷新。';
              document.querySelector('#sched-submit').disabled = true;
            }
          } else {
            if (scheduledEditId === Number(id)) scheduledEditId = null;
            refreshPage(pageScheduled, gen);
          }
        } catch (e) { toast(e.message, 'error'); }
      });
    } else if (role === 'stop') {
      el.addEventListener('click', async () => {
        const target = latestTasks.get(id);
        if (!target.running) return;
        const endpoint = SCHEDULED_STOP[target.type];
        if (!endpoint) { toast('该任务类型不支持中途停止', 'error'); return; }
        if (!confirm(`停止正在执行的计划任务「${target.name}」？已完成的部分会保留，未开始的条目会被取消。`)) return;
        el.disabled = true;
        try { await api(endpoint, { method: 'POST' }); }
        catch (e) { el.disabled = false; toast(e.message, 'error'); return; }
        if (gen !== pageGen || render !== scheduledRender || token !== identity || localStorage.getItem('emby_token') !== identity) return;
        toast('已请求停止，等待任务退出');
        startRunningWatch();
      });
    }
  });

  // 等待和运行期间每 5 秒同步列表，只有已启动的任务显示「已运行」。
  // 离开页面或重渲染后由 currentRun() 自停。
  const applyScheduledState = item => {
    const id = String(item.id);
    latestTasks.set(id, item);
    const state = document.querySelector(`[data-scheduled-state="${item.id}"]`);
    if (state) state.innerHTML = scheduledBadge(item);
    const elapsed = document.querySelector(`[data-scheduled-elapsed="${item.id}"]`);
    if (elapsed) {
      if (item.running && item.started_at) { elapsed.dataset.started = item.started_at; elapsed.hidden = false; }
      else { elapsed.hidden = true; delete elapsed.dataset.started; elapsed.textContent = ''; }
    }
    const last = document.querySelector(`[data-scheduled-last="${item.id}"]`);
    if (last) last.textContent = scheduledNote(item);
    const run = document.querySelector(`[data-role="run"][data-id="${item.id}"]`);
    if (run) {
      run.disabled = !!active(item) || scheduledRunHolds.get(`${identity}:${id}`) > Date.now();
      run.title = runTitle(item);
    }
    document.querySelectorAll(`[data-id="${id}"]:is([data-role="edit"], [data-role="del"], [data-role="toggle"]):not([aria-busy])`).forEach(el => { el.disabled = !!item.waiting; });
    if (editing?.id === item.id) {
      document.querySelector('#sched-form fieldset').disabled = !!item.waiting;
      document.querySelector('#sched-edit-note').hidden = !item.waiting;
    }
    const stop = document.querySelector(`[data-role="stop"][data-id="${item.id}"]`);
    if (stop) stop.hidden = !(item.running && scheduledStopSupported(item));
  };
  const tickElapsed = () => document.querySelectorAll('[data-scheduled-elapsed]:not([hidden])').forEach(el => { el.textContent = scheduledElapsed(el.dataset.started); });
  const currentRun = () => gen === pageGen && render === scheduledRender && token === identity && localStorage.getItem('emby_token') === identity;
  function startRunningWatch() {
    clearInterval(scheduledRunningTimer); scheduledRunningTimer = null;
    if (!currentRun()) return;
    let ticks = 0;
    const watch = setInterval(async () => {
      if (!currentRun()) { clearInterval(scheduledRunningTimer); scheduledRunningTimer = null; return; }
      tickElapsed();
      if (ticks++ % 5) return;
      let latest;
      try { latest = await api('/scheduled'); } catch { return; }
      if (!currentRun() || watch !== scheduledRunningTimer) return;
      const rows = latest.items || [];
      rows.forEach(applyScheduledState);
      tickElapsed();
      if (!rows.some(active)) { clearInterval(scheduledRunningTimer); scheduledRunningTimer = null; }
    }, 1000);
    scheduledRunningTimer = watch;
  }
  tickElapsed();
  if (items.some(active)) startRunningWatch();
}

/* ---------------------------------------------------------------- 运行日志 */
let logsStop = null;
let logsEpoch = 0;

function stopLogsPolling() {
  logsEpoch++;
  logsStop?.();
  logsStop = null;
}

async function pageLogs() {
  stopLogsPolling();
  if (!me || !me.is_admin) {
    content.innerHTML = `<section class="panel">${empty('仅管理员可用', '运行日志只对管理员开放。')}</section>`;
    return;
  }
  const gen = pageGen, epoch = logsEpoch, identity = token;
  logsStop = mountLogStream(content, {
    token: identity,
    current: () => epoch === logsEpoch && gen === pageGen && identity === token
      && localStorage.getItem('emby_token') === identity,
    onUnauthorized: () => {
      stopLogsPolling();
      localStorage.removeItem('emby_token');
      location.href = '/';
    }
  });
}

let firewallStop = null;
function stopSecurity() { if (firewallStop) { firewallStop(); firewallStop = null; } }

/* ---------------------------------------------------------------- 路由 */
const pages = {
  overview: pageOverview,
  libraries: pageLibraries,
  items: pageItems,
  settings: pageSettings,
  'settings-libraries': pageLibraries,
  firewall: pageFirewall,
  logs: pageLogs,
  scrape: pageScrape,
  translate: pageTranslate,
  scheduled: pageScheduled,
  tasks: pageTasks
};

function navigatePage(name) {
  const hash = '#' + name;
  // 显式导航只由这里渲染；直接设置 location.hash 也会触发 popstate。
  if (location.hash !== hash) history.pushState(null, '', hash);
  void page(name);
}

// pageGen 是本轮导航的代号。页面函数在 await 之后拿它比对：快速连点导航时，
// 先发出的慢请求可能后返回，把已经渲染好的新页面整页覆盖掉（导航高亮还停在新的那个）。
let pageGen = 0;

async function page(name) {
  // 浮层属于来源页上下文，切页/前进后退时先收起（P1-7）。
  if (name === 'settings-libraries') name = 'libraries'; // 兼容 v2.3.17 的旧设置链接
  if (name === 'activity') name = 'firewall'; // 旧书签/历史记录仍指向防火墙页
  if (name === 'translate') name = 'scrape'; // 旧翻译书签归并到资料处理页
  createdAPIKey = null; // 导航销毁仅在创建页暂存的 Emby API 密钥原文。
  if (typeof scheduledWatchStop === 'function') { scheduledWatchStop(); scheduledWatchStop = null; }
  if (typeof stopDashboardPolling === 'function') stopDashboardPolling();
  stopLibrarySprites();
  stopSecurity();
  if (typeof closeOverlaysForNavigation === 'function') closeOverlaysForNavigation();
  stopScrapePolling();
  stopLogsPolling();
  stopTasksPolling();
  closeCardMenu(false);
  if (typeof stopTranslationPolling === 'function') stopTranslationPolling();
  stopProbePolling();
  // 切页即换 DOM：旧页面挂着的延时句柄（探测面板/扫描面板自动收起）必须作废，
  // 否则它会在新页面上命中同名元素，把不该关的面板关掉。
  cancelProbeHide();
  cancelScanHide();
  const gen = ++pageGen;
  setMeta(name);
  content.innerHTML = skeletonPanel();
  const fn = pages[name];
  if (!fn) { content.innerHTML = `<div class="panel">${empty('模块即将开放', '请先使用上方导航。')}</div>`; return; }
  try {
    await fn();
    if (gen === pageGen && typeof titleEl !== 'undefined') { titleEl.setAttribute?.('tabindex', '-1'); titleEl.focus?.({ preventScroll: true }); }
  } catch (error) {
    // 已经切到别的页面了，这个错误属于上一次导航，别把新页面替换成错误页。
    if (gen !== pageGen) return;
    content.innerHTML = `<div class="panel error" style="border-color:#a64952">${icon('alert')} ${esc(error.message || error)}</div>`;
  }
}

/* ------------------------------------------------------------ 媒体信息探测 */
// 与扫库相互独立：探测只读 .strm 直链、跑 ffprobe、把结果写回 NFO，不写索引库。
let probeTimer = null;
// 探测完成后自动收面板的延时句柄。切页会重建 DOM，旧句柄若不取消，
// 8 秒后会隐藏新页面上的同名面板（表现为「进媒体场面板自己弹出来又消失」）。
let probeHideTimer = null;

function probeEls() {
  return {
    panel: document.querySelector('#probe-progress'),
    title: document.querySelector('#probe-progress-title'),
    count: document.querySelector('#probe-progress-count'),
    fill: document.querySelector('#probe-progress-fill'),
    detail: document.querySelector('#probe-progress-detail'),
    failures: document.querySelector('#probe-failures'),
    announcement: document.querySelector('#probe-progress-announcement')
  };
}

function cancelProbeHide() {
  if (probeHideTimer) { clearTimeout(probeHideTimer); probeHideTimer = null; }
}

// hideProbePanelLater 8 秒后收起探测面板（有失败时保留，方便对照失败条数）。
// 只隐藏当前这一次渲染持有的元素，且在探测重新开始或切页时作废。
function hideProbePanelLater() {
  cancelProbeHide();
  probeHideTimer = setTimeout(() => {
    probeHideTimer = null;
    if (probeTimer) return; // 又开始了新的一轮，交给它自己收
    const el = probeEls();
    if (el.panel) el.panel.hidden = true;
  }, 8000);
}

function renderProbeProgress(p, announce = false) {
  const el = probeEls();
  if (!el.panel) return; // 不在媒体墙页面时只保持轮询，不渲染
  if (!p || (!p.running && !p.finished_at)) { el.panel.hidden = true; return; }
  el.panel.hidden = false;
  el.title.textContent = p.running ? '正在探测媒体信息' : (p.cancelled ? '探测已中止' : (p.error || p.failed ? '探测结束（存在错误）' : '探测完成'));
  renderTaskProgress(el, p, '正在读取源信息…', '失败样例', announce);
}

function stopProbePolling() {
  if (probeTimer) { probeTimer(); probeTimer = null; }
  cancelProbeHide();
}

function setProbeButton(busy) {
  const btn = document.querySelector('#probe-media');
  if (!btn) return;
  btn.disabled = busy;
  const span = btn.querySelector('span');
  if (span) span.textContent = busy ? '探测中…' : '探测媒体信息';
}

function probeProgressUnavailable(delay) {
  const el = probeEls();
  if (!el.panel) return;
  el.panel.hidden = false;
  el.title.textContent = '探测状态未确认';
  el.fill.removeAttribute('value');
  el.detail.textContent = delay === null
    ? '进度读取受限，任务状态未确认。请检查登录或权限后重新进入媒体墙。'
    : `进度暂不可用，任务状态未确认；${delay / 1000}秒后自动重试。`;
  setProbeButton(true); // 未确认空闲前，不允许盲目重复启动。
}

function startProbePolling(announced = false) {
  stopProbePolling();
  const gen = pageGen, requestGen = wallGen;
  let observedRunning = announced;
  setProbeButton(true);
  probeTimer = startProgressPolling('/probe/media/progress', p => {
    if (gen !== pageGen || requestGen !== wallGen) return;
    // 初读的历史终态不是本次任务完成通知；未知状态也不生成终态。
    renderProbeProgress(p, !p.running && !!p.finished_at && observedRunning);
    if (p.running) { observedRunning = true; setProbeButton(true); return; }
    stopProbePolling();
    setProbeButton(false);
    if (p.finished_at && !p.failed && !p.error) hideProbePanelLater();
  }, delay => {
    if (gen !== pageGen || requestGen !== wallGen) return;
    probeProgressUnavailable(delay);
    if (delay === null) stopProbePolling();
  });
}

async function runProbeAll() {
  const gen = pageGen, requestGen = wallGen;
  stopProbePolling();
  setProbeButton(true);
  const el = probeEls();
  if (el.panel) {
    el.panel.hidden = false;
    el.title.textContent = '正在启动探测…';
    el.count.textContent = '';
    el.detail.textContent = '';
    el.fill.removeAttribute('value');
    el.failures.hidden = true;
    el.announcement.textContent = '';
  }
  try {
    // 默认只补缺：已含 streamdetails 的条目跳过，避免每次全库重探（远程探测很慢）。
    const r = await api('/probe/media', { method: 'POST', body: JSON.stringify({ only_missing: true }) });
    if (gen !== pageGen || requestGen !== wallGen) return;
    if (!r.total) {
      toast(r.message || '没有可探测的影片');
      setProbeButton(false);
      if (el.panel) el.panel.hidden = true;
      return;
    }
    toast(`开始探测 ${r.total} 条影片`);
    startProbePolling(true);
  } catch (e) {
    if (gen !== pageGen || requestGen !== wallGen) return;
    toast(e.message, 'error');
    if (e.status === 401 || e.status === 403) probeProgressUnavailable(null);
    else { probeProgressUnavailable(3000); startProbePolling(); }
  }
}

async function probeItem(id) {
  toast('正在探测…');
  try {
    const r = await api('/items/' + id + '/probe', { method: 'POST' });
    toast(probeSummary(r.info), 'ok');
  } catch (e) { toast(e.message, 'error'); }
}

// probeSummary 把探测结果压成一行可读摘要，作为单条探测的即时反馈。
function probeSummary(info) {
  if (!info) return '探测完成';
  const video = info.video || {};
  const parts = [];
  if (video.width && video.height) parts.push(`${video.width}x${video.height}`);
  if (video.codec) parts.push(String(video.codec).toUpperCase());
  if (video.profile) parts.push(video.profile);
  if (video.framerate) parts.push(`${Number(video.framerate).toFixed(2)}fps`);
  const bitrate = info.bitrate || video.bitrate;
  if (bitrate) parts.push(`${(bitrate / 1000000).toFixed(2)} Mbps`);
  return parts.length ? '已写入 NFO：' + parts.join(' · ') : '已写入 NFO';
}

/* ---------------------------------------------------------------- 扫描进度 */
const scanPanel = document.querySelector('#scan-progress');
const scanTitle = document.querySelector('#scan-progress-title');
const scanCount = document.querySelector('#scan-progress-count');
const scanFill = document.querySelector('#scan-progress-fill');
const scanDetail = document.querySelector('#scan-progress-detail');
const scanClose = document.querySelector('#scan-progress-close');
let scanTimer = null;
let scanSubmitting = false;
var scanBlocked = false; // 全部扫描和单库扫描共用同一提交门。
let scanObservation = 0;
// R2：首读历史终态不是通知；运行身份用 instance_id+run_id 识别，
// 不比较秒级时间戳，也不在重启后把重新编号的 task_id 当同一轮运行。
let scanFirstRead = true;
const scanObservedRuns = new Set();
const scanNotifiedRuns = new Set();
let scanWallRefresh = null; // 只刷新本次提交来源的媒体墙，不跟随后来的导航/筛选。

function scanRunKey(p) {
  if (p && p.instance_id && p.run_id) return p.instance_id + ':' + p.run_id;
  if (p && Number.isSafeInteger(p.task_id) && p.task_id > 0) return 'task:' + p.task_id;
  return '';
}

async function readScanProgress(path, options) {
  const p = await api(path, options);
  const pending = scanWallRefresh;
  if (!p || typeof p.running !== 'boolean' || !pending?.accepted || !pending.taskId) return p;
  if (p.running && Number(p.task_id) === pending.taskId) return p;
  // 202 后首读可能仍是旧任务（含 running）；始终按本次 task_id 确认。
  const task = await api('/tasks/' + pending.taskId, options);
  if (scanWallRefresh !== pending) return p;
  if (task.task_id !== undefined && Number(task.task_id) !== pending.taskId) throw new Error('scan task identity mismatch');
  if (task.status === 'queued' || task.status === 'running') return { running: true, task_id: pending.taskId, mode: task.mode, finished_at: null };
  if (!['succeeded', 'failed', 'skipped'].includes(task.status)) throw new Error('invalid scan task status');
  // 极快完成时服务器进度可能还停在上一轮；task 是当前提交的权威身份，
  // 此时清空 instance/run，让完成通知按 task:<id> 归并，而不是冒充旧 run。
  const stale = Number(p.task_id) !== pending.taskId;
  const result = task.result && typeof task.result === 'object' && !Array.isArray(task.result) ? task.result : null;
  const current = result ? { ...result } : (stale ? {} : p);
  if (result && Number.isFinite(result.groups_total) && Number.isFinite(result.groups_done)) {
    current.total = result.groups_total; current.done = result.groups_done;
  }
  return { ...current, mode: task.mode || current.mode,
    instance_id: stale ? '' : p.instance_id, run_id: stale ? '' : p.run_id,
    task_id: pending.taskId, running: false, finished_at: task.finished_at || (!stale ? p.finished_at : null),
    error: task.error || (task.status === 'succeeded' ? current.error || '' : '扫描任务未成功完成'), task_confirmed: true };
}
// 扫描完成后面板自动收起的延时句柄。与 probeHideTimer 同理：
// 句柄不托管时，上一轮排下的 4 秒定时器会关掉下一轮刚显示出来的面板
//（而那时轮询已停，面板再也不会被显示回来）。
let scanHideTimer = null;

function cancelScanHide() {
  if (scanHideTimer) { clearTimeout(scanHideTimer); scanHideTimer = null; }
}

function baseName(path) {
  return String(path || '').split(/[\\/]/).filter(Boolean).pop() || '';
}

// Native progress: omitting value means indeterminate; unavailable reads must not
// retain an old percentage or imply that the server-side task has stopped.
function setScanIndicator(value, state) {
  if (scanTitle.title !== scanTitle.textContent) scanTitle.title = scanTitle.textContent;
  scanPanel.dataset.state = state;
  scanFill.hidden = state === 'unavailable';
  if (value === null) scanFill.removeAttribute('value');
  else scanFill.setAttribute('value', String(value));
}

function renderScanProgress(p) {
  if (!p || (!p.running && !p.finished_at)) { scanPanel.hidden = true; scanClose.hidden = true; return; }
  scanPanel.hidden = false;
  const hasFailure = p.error || p.failed || p.incomplete;
  const summary = !p.running && p.library_results?.length ? p.library_results : null;
  scanClose.hidden = p.running || (!hasFailure && !summary && !p.auto_scrape);
  const summaryBox = document.querySelector('#scan-library-summary');
  if (summaryBox) {
    summaryBox.hidden = !summary;
    summaryBox.innerHTML = summary ? scanLibrarySummary(summary) : '';
  }
  const lib = p.libraries > 1 ? `${p.library_name || '媒体库'}（${p.library_index}/${p.libraries}）` : (p.library_name || '媒体库');
  const title = p.running ? `正在扫描 ${lib}`
    : `${hasFailure ? '扫描结束（存在错误）' : '扫描完成'} ${summary?.length > 1 ? `${summary.length} 个媒体库` : lib}`;
  if (scanTitle.textContent !== title) scanTitle.textContent = title;
  const groupMode = p.mode === 'incremental' || p.mode === 'full';
  const { total, done, percent } = progressCounts(groupMode && Number.isFinite(p.groups_total) && Number.isFinite(p.groups_done)
    ? { total: p.groups_total, done: p.groups_done } : p);
  const measured = Number.isFinite(Number(total)) && Number(total) > 0 && Number.isFinite(Number(done)) && Number(done) >= 0;
  const processed = Number.isFinite(Number(done)) && Number(done) >= 0 ? done : '—';
  scanCount.textContent = measured ? `${done}/${total}${groupMode ? ' 组' : ''}`
    : `${processed} 已处理${p.running ? ' · 总量待确认' : ''}`;
  setScanIndicator(measured ? Math.max(0, Math.min(100, percent)) : (p.running ? null : (hasFailure ? 0 : 100)),
    p.running ? 'running' : (hasFailure ? 'error' : 'complete'));
  const parts = [];
  if (groupMode) {
    parts.push(p.mode === 'incremental' ? '增量扫描' : '全量重建');
    parts.push(`未变化 ${p.unchanged_groups || 0}`, `新增 ${p.added || 0}`, `索引更新 ${p.updated || 0}`, `删除 ${p.deleted || 0}`);
    if (p.cleanup_performed) parts.push('已完成缺失索引清理检查');
    else if (!p.running) parts.push('未执行缺失索引清理（保留原索引）');
    if (p.incomplete) parts.push('未完成：部分成果已保留，请核对错误后重试');
  }
  if (p.success) parts.push(`已刮削 ${p.success}`);
  if (p.pending) parts.push(`未刮削 ${p.pending}`);
  if (p.unreadable_nfo) parts.push(`NFO 不可读 ${p.unreadable_nfo}（已保留原元数据）`);
  if (p.skipped) parts.push(`跳过 ${p.skipped}`);
  if (p.failed) parts.push(`失败 ${p.failed}`);
  if (p.running && p.current) parts.push(`当前 ${baseName(p.current)}`);
  if (p.error) parts.push(`错误：${p.error}`);
  if (p.auto_scrape) {
    const auto = p.auto_scrape;
    const state = {
      disabled: '本次未启用自动刮削', no_candidates: '没有符合条件的新媒体',
      not_configured: '未启动自动刮削：MetaTube 未配置', busy: '未启动自动刮削：刮削服务繁忙',
      unavailable: '未启动自动刮削：无法读取设置或新媒体',
      running: '已启动自动刮削', started: '已启动自动刮削',
      succeeded: '自动刮削已完成', failed: '自动刮削未完整完成'
    };
    parts.push(state[auto.status] || '自动刮削状态未确认');
    if (auto.candidate_count) parts.push(`本次自动刮削候选 ${auto.candidate_count} 条`);
    if (auto.error) parts.push(auto.error);
  }
  scanDetail.textContent = parts.join(' · ') || (p.running ? '正在读取目录…' : '');
}

function stopScanPolling() {
  if (scanTimer) { scanTimer(); scanTimer = null; }
  cancelScanHide();
  scanObservation++;
}

function setScanBusy(busy) {
  scanBlocked = !!busy;
  const intake = document.querySelector('#intake-scan');
  if (intake) intake.disabled = scanBlocked || !document.querySelector('#intake-library').options[1];
}

function scanProgressUnavailable(delay) {
  scanPanel.hidden = false;
  scanTitle.textContent = '扫描状态未确认';
  scanClose.hidden = true;
  scanCount.textContent = '等待状态确认';
  setScanIndicator(null, 'unavailable');
  scanDetail.textContent = delay === null
    ? '进度读取受限，任务状态未确认。请检查登录或权限后刷新页面。'
    : `进度暂不可用，任务状态未确认；${delay / 1000}秒后自动重试。`;
  setScanBusy(true);
}

function startScanPolling() {
  stopScanPolling();
  setScanBusy(true);
  scanTimer = startProgressPolling('/scan/progress', p => {
    if (p.running && scanWallRefresh?.accepted && Number(p.task_id) === scanWallRefresh.taskId) scanWallRefresh.sawRunning = true;
    if (!p.running && scanSubmitting) {
      // 异步提交在途：首个GET可能早于 worker 启动，或读到上一轮终态。
      // 不把在途提交误判为空闲，也不停止后续观察。
      scanPanel.hidden = false;
      scanTitle.textContent = '扫描请求进行中';
      scanClose.hidden = true;
      scanCount.textContent = '等待服务器响应';
      setScanIndicator(null, 'loading');
      scanDetail.textContent = '扫描请求仍在等待响应，当前任务状态尚未确认。';
      setScanBusy(true);
      return;
    }
    if (scanFirstRead && !p.running && !scanWallRefresh) {
      // 初次打开就先读到空闲/历史终态：不展示、不安排收起动画，按钮恢复可用。
      scanFirstRead = false;
      scanPanel.hidden = true;
      scanClose.hidden = true;
      setScanBusy(false);
      stopScanPolling();
      return;
    }
    scanFirstRead = false;
    const runKey = scanRunKey(p);
    if (p.running) {
      if (runKey) scanObservedRuns.add(runKey);
      renderScanProgress(p);
      setScanBusy(true);
      return;
    }
    if (runKey && scanNotifiedRuns.has(runKey)) {
      // 同一轮终态只通知一次；换页/回到首页不重复弹窗。
      scanPanel.hidden = true;
      scanClose.hidden = true;
      setScanBusy(false);
      stopScanPolling();
      return;
    }
    if (runKey) scanNotifiedRuns.add(runKey);
    renderScanProgress(p);
    setScanBusy(false);
    if (!p.running) {
      const pending = scanWallRefresh;
      scanWallRefresh = null;
      if (p.task_confirmed) pending?.onUpdate?.(p.task_id, p.auto_scrape ?? null);
      if (pending?.accepted && (p.task_confirmed || pending.sawRunning) &&
          pending.gen === pageGen && pending.wall === wallGen && pending.identity === token &&
          localStorage.getItem('emby_token') === pending.identity &&
          pages[location.hash.replace('#', '')] === pageItems) reloadWall();
      stopScanPolling();
      if (p.finished_at && !p.failed && !p.error && !p.incomplete && !p.auto_scrape && !p.library_results?.length) {
        const observation = scanObservation;
        scanHideTimer = setTimeout(() => {
          if (observation !== scanObservation || scanSubmitting || scanTimer) return;
          scanHideTimer = null;
          scanPanel.hidden = true;
        }, 4000);
      }
    }
  }, delay => {
    scanProgressUnavailable(delay);
    if (delay === null) stopScanPolling();
  }, () => scanSubmitting, readScanProgress);
}

async function runScan(libraryId, onUpdate) {
  // 行内入口也必须服从全局状态：提交在途、状态未知或已确认运行均不可再次POST。
  if (scanSubmitting || scanBlocked || localStorage.getItem('emby_token') !== token) return;
  const gen = pageGen, requestGen = wallGen;
  const pending = { gen, wall: requestGen, identity: token, accepted: false, taskId: null, sawRunning: false, onUpdate };
  scanWallRefresh = pending;
  scanSubmitting = true;
  let completed = false, denied = false;
  scanPanel.hidden = false;
  scanTitle.textContent = '正在启动扫描…';
  scanClose.hidden = true;
  scanCount.textContent = '等待服务器响应';
  scanDetail.textContent = '任务在后台执行，不必停留在当前页面。';
  setScanIndicator(null, 'loading');
  startScanPolling();
  try {
    // 异步入口：202 只代表任务已排队，进度与计数由 /scan/progress 观察器呈现。
    // 全部扫描表示范围为所有媒体库；手动入口仍固定增量。
    const url = `/tasks/scan?library_id=${encodeURIComponent(libraryId ?? '')}&mode=incremental`.replace('library_id=&', '');
    const accepted = await api(url, { method: 'POST' });
    if (scanWallRefresh !== pending || pending.identity !== token || localStorage.getItem('emby_token') !== pending.identity) return;
    pending.accepted = true;
    pending.taskId = Number.isSafeInteger(accepted?.task_id) && accepted.task_id > 0 ? accepted.task_id : null;
    completed = true;
    if (pending.taskId) onUpdate?.(pending.taskId);
    toast('扫描任务已启动，可在进度面板中查看状态');
  } catch (e) {
    toast(e.message, 'error');
    denied = e.status === 401 || e.status === 403;
  } finally {
    scanSubmitting = false;
  }
  // 提交失败不重放POST；响应结束后只通过同一观察器重新确认全局状态。
  if (scanWallRefresh !== pending || pending.identity !== token || localStorage.getItem('emby_token') !== pending.identity) return;
  if (denied) { scanWallRefresh = null; stopScanPolling(); scanProgressUnavailable(null); }
  else startScanPolling();
  // 全局工具栏跨页面继续观察；提交回包不得刷新用户已切走/重新筛选的页面。
  const name = location.hash.replace('#', '');
  if (completed && gen === pageGen && requestGen === wallGen && pages[name] === pageItems) {
    reloadWall();
    pending.wall = wallGen; // 接受时的兼容刷新不使完成刷新误认作用户换筛选。
  }
}

function clearSessionView() {
  if (typeof scheduledWatchStop === 'function') { scheduledWatchStop(); scheduledWatchStop = null; }
  if (typeof stopDashboardPolling === 'function') stopDashboardPolling();
  stopLibrarySprites();
  stopSecurity();
  createdAPIKey = null;
  settingsCategory = 'account';
  me = null;
  ++pageGen;
  ++wallGen;
  scanWallRefresh = null;
  scanFirstRead = true;
  scanObservedRuns.clear();
  scanNotifiedRuns.clear();
  stopScrapePolling();
  if (typeof stopTranslationPolling === 'function') stopTranslationPolling();
  stopProbePolling();
  stopScanPolling();
  cancelProbeHide();
  cancelScanHide();
  closeOverlaysForNavigation();
  content.innerHTML = '';
  scanPanel.hidden = true;
}

async function logoutCurrentSession(button) {
  const requestToken = token;
  if (localStorage.getItem('emby_token') !== requestToken || button.disabled) return;
  button.disabled = true;
  try {
    const response = await fetch('/api/auth/logout', { method: 'POST', headers: { 'X-Emby-Token': requestToken } });
    if (localStorage.getItem('emby_token') !== requestToken) return;
    if (!response.ok && response.status !== 401) throw new Error('退出失败，请重试');
    clearSessionView();
    localStorage.removeItem('emby_token');
    token = null;
    window.location.replace('/');
  } catch (error) {
    if (localStorage.getItem('emby_token') === requestToken) toast(error.message || '退出失败，请重试', 'error');
  } finally {
    button.disabled = false;
  }
}

function identityStorageChanged(event) {
  if ((event.key === 'emby_token' || event.key === null) && localStorage.getItem('emby_token') !== token) {
    clearSessionView();
    window.location.replace('/');
  }
}

/* —— U-01 自升级：左下角版本号、更新弹窗，以及「下载 → 校验 → 替换 → 重启」进度 ——
   仅管理员可操作。页面打开时静默检查一次（走后端 10 分钟缓存），有新版本就在
   左下角版本号旁显示徽标；管理员点击版本号才打开弹窗。升级流程不允许指定版本或
   下载源：POST 的 version 必须是刚检查到的那一个，由后端重新核对。 */
const updateCache = { version: '', current: '', notes: '' };
let updateBusy = false;

const delay = ms => new Promise(resolve => setTimeout(resolve, ms));

function setUpdateBadge(version) {
  const badge = document.querySelector('#version-badge');
  if (!badge) return;
  badge.hidden = !version;
  badge.title = version ? '有新版本 ' + version : '';
}

function showUpdateStatus(text, kind) {
  const status = document.querySelector('#update-status');
  if (!status) return;
  status.hidden = !text;
  status.textContent = text || '';
  status.classList.toggle('is-error', kind === 'error');
  status.classList.toggle('is-ok', kind === 'ok');
}

function renderUpdateProgress(state) {
  const wrap = document.querySelector('#update-progress');
  if (!wrap) return;
  const fill = document.querySelector('#update-progress-fill');
  const label = document.querySelector('#update-progress-label');
  const phase = state && state.phase;
  if (!phase || phase === 'idle' || phase === 'failed') {
    wrap.hidden = true;
    wrap.classList.remove('is-indeterminate');
    if (fill) fill.style.width = '';
    if (label) label.textContent = '';
    return;
  }
  wrap.hidden = false;
  const total = Number(state.total_bytes) || 0;
  const done = Number(state.downloaded_bytes) || 0;
  if (phase === 'downloading') {
    if (total > 0) {
      const percent = Math.min(100, Math.round(done / total * 100));
      wrap.classList.remove('is-indeterminate');
      fill.style.width = percent + '%';
      label.textContent = `已下载 ${percent}% · ${fmtSize(done)} / ${fmtSize(total)}`;
    } else {
      wrap.classList.add('is-indeterminate');
      fill.style.width = '';
      label.textContent = `正在下载升级包… ${fmtSize(done)}`;
    }
    return;
  }
  const labels = { verifying: '正在校验升级包…', installing: '正在替换程序…', restarting: '正在重启服务…' };
  wrap.classList.add('is-indeterminate');
  fill.style.width = '';
  label.textContent = labels[phase] || '正在升级…';
}

function renderUpdate(result) {
  document.querySelector('#update-current').textContent = result.current || '未知';
  document.querySelector('#update-latest').textContent = result.latest || '未知';
  document.querySelector('#update-summary').textContent = result.available
    ? `发现新版本 ${result.latest}，可以升级。`
    : '当前已是最新版本。';
  const notes = document.querySelector('#update-notes');
  notes.hidden = !result.notes;
  notes.textContent = result.notes || '';
  const apply = document.querySelector('#update-apply');
  apply.hidden = !result.available;
  apply.disabled = updateBusy;
  apply.textContent = '立即升级';
  document.querySelector('#update-check').disabled = updateBusy;
  document.querySelector('#update-reload').hidden = true;
}

async function refreshUpdate(force) {
  const summary = document.querySelector('#update-summary');
  if (summary && !updateCache.version) summary.textContent = '正在检查更新…';
  try {
    const result = await api(force ? '/update/check' : '/update', force ? { method: 'POST' } : {});
    updateCache.current = result.current || '';
    updateCache.version = result.available ? (result.latest || '') : '';
    updateCache.notes = result.notes || '';
    setUpdateBadge(updateCache.version);
    const overlay = document.querySelector('#update-overlay');
    if (overlay && overlay.open) renderUpdate(result);
    return result;
  } catch (error) {
    const overlay = document.querySelector('#update-overlay');
    if (overlay && !overlay.hidden) {
      showUpdateStatus('检查更新失败：' + (error.message || '网络错误'), 'error');
      if (summary) summary.textContent = '暂时无法检查更新。';
      const apply = document.querySelector('#update-apply');
      if (apply) apply.hidden = true;
    }
    return null;
  }
}

async function openUpdateDialog() {
  const overlay = document.querySelector('#update-overlay');
  if (!overlay || overlay.open) return;
  overlayPush('#update-overlay');
  showUpdateStatus('');
  renderUpdateProgress(null);
  const apply = document.querySelector('#update-apply');
  apply.hidden = true;
  if (updateCache.version) {
    renderUpdate({ current: updateCache.current, latest: updateCache.version, available: true, notes: updateCache.notes });
  } else {
    document.querySelector('#update-summary').textContent = '正在检查更新…';
  }
  await refreshUpdate(false);
}

function closeUpdateDialog() {
  const overlay = document.querySelector('#update-overlay');
  if (!overlay || !overlay.open) return;
  overlayPop('#update-overlay');
}

function updateFailed(message) {
  updateBusy = false;
  renderUpdateProgress(null);
  const apply = document.querySelector('#update-apply');
  if (apply) { apply.hidden = false; apply.disabled = false; }
  document.querySelector('#update-check').disabled = false;
  showUpdateStatus('升级失败：' + (message || '未知原因'), 'error');
}

function updateSucceeded(version) {
  updateBusy = false;
  renderUpdateProgress(null);
  updateCache.current = version;
  updateCache.version = '';
  setUpdateBadge('');
  const text = document.querySelector('#version-text');
  if (text) text.textContent = version;
  document.querySelector('#update-summary').textContent = `已升级到 ${version}。`;
  showUpdateStatus(`已升级到 ${version}。重新加载页面即可使用新版本前端资源。`, 'ok');
  document.querySelector('#update-apply').hidden = true;
  document.querySelector('#update-check').disabled = false;
  document.querySelector('#update-reload').hidden = false;
  toast('升级完成：' + version);
}

async function waitForRestart(target) {
  showUpdateStatus('程序已替换，服务正在重启，等待恢复…');
  renderUpdateProgress({ phase: 'restarting' });
  const deadline = Date.now() + 10 * 60 * 1000;
  // 重启窗口内可能短暂读到旧进程的 /api/version；只有服务持续在线
  // 90 秒仍是旧版本才判失败，避免把关停前的正常响应误报成失败。
  let upSince = 0;
  while (Date.now() < deadline) {
    await delay(1000);
    let up = false;
    try {
      const health = await fetch('/healthz', { cache: 'no-store' });
      up = health.ok;
    } catch { /* 进程重启中 */ }
    if (!up) { upSince = 0; continue; }
    if (!upSince) upSince = Date.now();
    try {
      const response = await fetch('/api/version', { cache: 'no-store' });
      if (!response.ok) continue;
      const info = await response.json();
      const version = String(info.version || '');
      // 构建版本形如 v2.2.7-234a220：允许 tag 后缀，但必须落在同一版本上。
      if (version === target || version.startsWith(target + '-')) {
        updateSucceeded(version);
        return;
      }
      if (Date.now() - upSince > 90000) {
        updateFailed(`版本核对失败：服务运行 ${version || '未知'}，预期 ${target}。`);
        return;
      }
    } catch { /* 首个版本请求可能落在重启窗口，重试 */ }
  }
  updateFailed('等待升级恢复超时，请刷新页面或查看服务日志。');
}

async function pollUpgrade(target) {
  const labels = { idle: '准备升级…', downloading: '正在下载升级包…', verifying: '正在校验升级包…', installing: '正在替换程序…' };
  const deadline = Date.now() + 10 * 60 * 1000;
  while (Date.now() < deadline) {
    let state;
    try {
      state = await api('/update/status');
    } catch {
      // 服务已经开始关闭：直接转入等待恢复，不再把网络失败当升级失败。
      await waitForRestart(target);
      return;
    }
    if (state.phase === 'failed') { updateFailed(state.message); return; }
    renderUpdateProgress(state);
    if (state.phase === 'restarting') { await waitForRestart(target); return; }
    showUpdateStatus(labels[state.phase] || '正在升级…');
    await delay(1000);
  }
  updateFailed('升级等待超时，请查看服务日志确认状态。');
}

async function applyUpdate() {
  if (updateBusy || !updateCache.version) return;
  const target = updateCache.version;
  updateBusy = true;
  document.querySelector('#update-apply').disabled = true;
  document.querySelector('#update-check').disabled = true;
  showUpdateStatus('正在下载升级包…');
  renderUpdateProgress({ phase: 'downloading' });
  try {
    await api('/update/apply', { method: 'POST', body: JSON.stringify({ version: target }) });
  } catch (error) {
    updateBusy = false;
    document.querySelector('#update-apply').disabled = false;
    document.querySelector('#update-check').disabled = false;
    showUpdateStatus('升级未开始：' + (error.message || '请求失败'), 'error');
    return;
  }
  await pollUpgrade(target);
}

function initUpgrade(autoCheck = true) {
  const overlay = document.querySelector('#update-overlay');
  const button = document.querySelector('#version-btn');
  if (!button || !overlay) return;
  button.addEventListener('click', () => { void openUpdateDialog(); });
  document.querySelector('#update-close').addEventListener('click', closeUpdateDialog);
  document.querySelector('#update-later').addEventListener('click', closeUpdateDialog);
  overlay.addEventListener('click', event => { if (event.target.id === 'update-overlay') closeUpdateDialog(); });
  document.querySelector('#update-check').addEventListener('click', () => { void refreshUpdate(true); });
  document.querySelector('#update-apply').addEventListener('click', () => { void applyUpdate(); });
  document.querySelector('#update-reload').addEventListener('click', () => window.location.reload());
  if (autoCheck) void refreshUpdate(false);
}

async function boot() {
  if (!token) { window.location.replace('/'); return; }
  const requestToken = token;
  try {
    const response = await fetch('/emby/Users/Me', { headers: { 'X-Emby-Token': requestToken } });
    if (localStorage.getItem('emby_token') !== requestToken) return;
    if (response.status === 401) {
      localStorage.removeItem('emby_token');
      window.location.replace('/');
      return;
    }
    if (!response.ok) throw new Error('authentication unavailable');
    const dto = typeof response.json === 'function' ? await response.json().catch(() => null) : null;
    if (localStorage.getItem('emby_token') !== requestToken) return;
    me = dto ? { id: dto.Id, name: dto.Name || '', is_admin: !!(dto.Policy && dto.Policy.IsAdministrator) } : null;
  } catch {
    if (localStorage.getItem('emby_token') !== requestToken) return;
    // A failed validation is not evidence that the stored credential is invalid.
    content.innerHTML = `<section class="empty"><p role="alert">暂时无法验证登录状态，请检查服务或网络后重试。已保留登录凭据。</p><button id="auth-retry" class="btn btn-accent" type="button">重试验证</button></section>`;
    document.querySelector('#auth-retry').addEventListener('click', event => {
      event.currentTarget.disabled = true;
      boot();
    });
    return;
  }
  // 普通用户不允许进入 Web 管理页：清凭据回登录页（观看走 Emby 客户端）。
  // 管理员标记直接取 /Users/Me 的 Policy.IsAdministrator，避免额外请求。
  if (me && !me.is_admin) {
    localStorage.removeItem('emby_token');
    token = '';
    window.location.replace('/');
    return;
  }
  // 自升级只对管理员开放。
  const versionBtn = document.querySelector('#version-btn');
  if (versionBtn && (!me || !me.is_admin)) {
    versionBtn.disabled = true;
    versionBtn.title = '仅管理员可检查更新';
  }
  if (me && me.is_admin) initUpgrade(location.hash !== '#items');
  document.querySelectorAll('.nav-item').forEach(button => button.addEventListener('click', () => navigatePage(button.dataset.page)));
  // 前进/后退时按 URL（hash + query）重渲染当前页，筛选条件随 URL 一并恢复。
  window.addEventListener('popstate', () => {
    const hash = location.hash.replace('#', ''), name = hash === 'activity' ? 'firewall' : hash;
    page(pages[name] ? name : 'overview');
  });
  document.querySelector('#logout').addEventListener('click', event => { void logoutCurrentSession(event.currentTarget); });
  scanClose.addEventListener('click', () => {
    cancelScanHide();
    stopScanPolling();
    scanPanel.hidden = true;
    scanClose.hidden = true;
    setScanBusy(false);
  });
  window.addEventListener('scroll', () => wallMaybeLoadMore(), { passive: true });
  document.querySelector('#player-close').addEventListener('click', closePlayer);
  document.querySelector('#player-overlay').addEventListener('click', event => {
    if (event.target.id === 'player-overlay') closePlayer();
  });
  // 详情抽屉：点遮罩关闭（抽屉本体不关，便于选中文本复制路径）。
  detailOverlay.addEventListener('click', event => {
    if (event.target.id === 'detail-overlay') closeDetail();
  });
  document.querySelector('#scrape-overlay').addEventListener('click', event => {
    if (event.target.id === 'scrape-overlay') closeScrapePreview();
  });
  document.querySelector('#scrape-close').addEventListener('click', closeScrapePreview);
  // 全局扫描观察不阻塞初始页面；首读也经过同一超时/恢复链路。
  if (location.hash !== '#items') startScanPolling();
  // 媒体墙渲染后由同一探测观察器恢复，boot不再裸读探测进度。
  const hash = location.hash.replace('#', ''), initial = hash === 'activity' ? 'firewall' : hash;
  page(pages[initial] ? initial : 'overview');
}
window.addEventListener('storage', event => identityStorageChanged(event));
boot();

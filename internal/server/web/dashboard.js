'use strict';

// 首页独立控制器。只持有当前挂载的快照，不持久化监控数据或身份。
(function (global) {
  const escape = value => String(value ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  const finite = value => typeof value === 'number' && Number.isFinite(value) && value >= 0;
  // 轮询快照中的整张分钟表共用格式器，避免每个单元格都重新解析区域设置。
  const integers = new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 0 });
  const decimals = new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 2 });
  const axis = new Intl.NumberFormat('zh-CN', { notation: 'compact', maximumFractionDigits: 1 });
  const clockTime = new Intl.DateTimeFormat('zh-CN', { timeStyle: 'medium', hour12: false });
  const count = value => finite(value) ? integers.format(value) : '—';
  const decimal = value => finite(value) ? decimals.format(value) : '—';
  const latency = (value, overflow) => overflow === true ? '>60,000' : decimal(value);
  const clock = value => {
    if (typeof value !== 'string' || !value) return '—';
    const date = new Date(value);
    return Number.isFinite(date.getTime()) ? clockTime.format(date) : '—';
  };
  const duration = value => {
    if (!finite(value)) return '—';
    const seconds = Math.floor(value);
    return seconds >= 86400 ? `${Math.floor(seconds / 86400)} 天 ${Math.floor(seconds % 86400 / 3600)} 小时` : seconds >= 3600 ? `${Math.floor(seconds / 3600)} 小时 ${Math.floor(seconds % 3600 / 60)} 分` : `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒`;
  };
  function validSnapshot(data, minutes) {
    if (!data || typeof data !== 'object' || data.window_minutes !== minutes || typeof data.instance_id !== 'string' || !data.instance_id || !Number.isFinite(Date.parse(data.generated_at))) return false;
    if (!data.requests || !data.runtime || !data.tasks || !Array.isArray(data.tasks.recent) || !Array.isArray(data.series) || data.series.length !== minutes) return false;
    if (data.tasks.recent.some(task => !task || typeof task !== 'object')) return false;
    for (const key of ['total', 'errors_4xx', 'errors_5xx', 'sampled_seconds']) if (!finite(data.requests[key])) return false;
    for (const key of ['p50_ms', 'p95_ms', 'rate_per_second']) if (data.requests[key] !== null && !finite(data.requests[key])) return false;
    for (const key of ['p50_overflow', 'p95_overflow']) if (typeof data.requests[key] !== 'boolean') return false;
    for (const key of ['uptime_seconds', 'goroutines', 'heap_alloc_bytes', 'heap_inuse_bytes', 'go_sys_bytes', 'num_gc']) if (!finite(data.runtime[key])) return false;
    if (!finite(data.tasks.running)) return false;
    return data.series.every(point => point && Number.isFinite(Date.parse(point.start)) && typeof point.observed === 'boolean' &&
      ['requests', 'errors_4xx', 'errors_5xx', 'p50_ms', 'p95_ms'].every(key => point[key] === null || finite(point[key])) &&
      typeof point.p50_overflow === 'boolean' && typeof point.p95_overflow === 'boolean');
  }
  function chart(points, lines, unit, label, size = 646) {
    const values = points.flatMap(point => lines.map(line => point.observed && finite(point[line.key]) ? point[line.key] : null)).filter(finite);
    if (!values.length) return `<div class="dash-chart-empty">${unit === '次' ? '暂无请求观测' : '暂无延迟样本'}<span>无观测或超出有限桶的数据不绘制为零；详见数据表。</span></div>`;
    const max = Math.max(1, ...values), left = 46, top = 20, width = size - 66, height = 154;
    const x = index => left + index / Math.max(1, points.length - 1) * width;
    const y = value => top + height - value / max * height;
    const grid = (size < 400 ? [0, 1] : [0, 0.5, 1]).map(ratio => `<line class="dash-gridline" x1="${left}" x2="${left + width}" y1="${y(max * ratio)}" y2="${y(max * ratio)}"/><text class="dash-axis" x="${left - 8}" y="${y(max * ratio) + 4}" text-anchor="end">${escape(axis.format(max * ratio))}</text>`).join('');
    const paths = lines.map(line => {
      const valid = points.map(point => point.observed && finite(point[line.key]));
      let drawing = false;
      const path = points.map((point, index) => {
        const value = point[line.key];
        if (!valid[index]) { drawing = false; return ''; }
        const command = `${drawing ? 'L' : 'M'}${x(index).toFixed(2)},${y(value).toFixed(2)}`;
        drawing = true; return command;
      }).join(' ');
      const dots = points.map((point, index) => valid[index] ? `<circle class="dash-line-${line.tone}${!valid[index - 1] && !valid[index + 1] ? ' dash-point-isolated' : ''}" cx="${x(index).toFixed(2)}" cy="${y(point[line.key]).toFixed(2)}" r="2.5"/>` : '').join('');
      return `<path class="dash-line dash-line-${line.tone}${line.dashed ? ' dash-dashed' : ''}" d="${path}"/>${dots}`;
    }).join('');
    return `<svg viewBox="0 0 ${size} 210" role="img" aria-label="${escape(label)}"><title>${escape(label)}；横轴为分钟，纵轴单位${escape(unit)}。完整数值见下方数据表。</title>${grid}${paths}<text class="dash-axis" x="${left}" y="199">${escape(clock(points[0]?.start))}</text><text class="dash-axis" x="${left + width}" y="199" text-anchor="end">${escape(clock(points[points.length - 1]?.start))}</text></svg>`;
  }
  function mountDashboard(host, options) {
    const { apiRequest, isCurrent } = options;
    let active = true, paused = false, wide = false, fullscreenPending = false, reading = false, timer = null, request = null, cancelDeadline = null, serial = 0, minutes = 15, snapshot = null, failures = 0;
    let mediaSnapshot = null, mediaInstance = null, mediaWarning = '';
    const doc = host.ownerDocument || global.document;
    host.innerHTML = `<section id="overview-dashboard" class="dashboard" aria-label="运行监控首页" aria-live="off">
      <div class="dash-summary">
        <div><span><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 4v16M8 4v16M13 6v14M17 4l4 16"/></svg>影片总数</span><strong data-dash="total-count">—</strong></div>
        <a href="?status=pending#items"><span><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 13l3-9h12l3 9v7H3zm0 0h5l2 3h4l2-3h5"/></svg>待处理</span><strong data-dash="pending-count">—</strong></a>
        <div><span><svg viewBox="0 0 24 24" aria-hidden="true"><rect x="2" y="4" width="20" height="14" rx="2"/><path d="M8 21h8m-6-13 5 3-5 3z"/></svg>播放会话</span><strong data-dash="sessions-count">—</strong></div>
        <a href="#tasks"><span><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M2 12h5l3-9 4 18 3-9h5"/></svg>活跃任务</span><strong data-dash="tasks-count">—</strong></a>
      </div>
      <p class="dash-summary-note" data-dash="summary-note" role="status"></p>
      <div class="dash-statusbar">
        <div class="dash-tabs" role="tablist" aria-label="总览分区" data-dash="tabs">
          ${[['live', '现场'], ['media', '媒体'], ['trends', '趋势'], ['services', '服务']].map(([key, label], index) => `<button type="button" role="tab" id="dash-tab-${key}" aria-controls="dash-panel-${key}" aria-selected="${index === 0}" tabindex="${index === 0 ? 0 : -1}">${label}</button>`).join('')}
        </div>
        <button type="button" class="btn dash-wide" data-dash="wide" aria-pressed="false"><svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.5"><path d="M3 9V3h6m6 0h6v6m0 6v6h-6m-6 0H3v-6"/></svg><span data-dash="wide-label">大屏视图</span></button>
      </div>
      <p class="dash-feedback" data-dash="feedback" role="status" aria-live="polite"></p>
      <div class="dash-panel dash-live" id="dash-panel-live" role="tabpanel" aria-labelledby="dash-tab-live" tabindex="0">
      <section class="dash-card" aria-labelledby="overview-sessions-title">
        <div class="dash-panel-head"><h2 id="overview-sessions-title"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 4v16l13-8z"/></svg>正在播放</h2></div>
        <div id="overview-sessions" aria-live="polite">正在读取播放会话…</div>
      </section>
      <section class="dash-card" aria-labelledby="overview-tasks-title">
        <div class="dash-panel-head"><h2 id="overview-tasks-title"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 6h16M4 12h9M4 18h7m3-2 2 2 5-6"/></svg>运行与排队</h2></div>
        <div id="overview-tasks" aria-live="polite">正在读取任务…</div>
      </section>
      <section class="dash-card dash-full" aria-labelledby="overview-activity-title">
        <div class="dash-panel-head"><h2 id="overview-activity-title"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M3 11a9 9 0 1 1 2 7M3 5v6h6m3-4v5l3 2"/></svg>最近活动</h2><a href="#activity">全部记录 →</a></div>
        <div id="overview-activity" aria-live="polite">正在读取播放记录…</div>
        <details id="overview-activity-disclosure" class="dash-disclosure" hidden><summary>展开更多活动</summary><div id="overview-activity-more"></div></details>
      </section>
      </div>
      <div class="dash-panel" id="dash-panel-media" role="tabpanel" aria-labelledby="dash-tab-media" tabindex="0" hidden>
      <section class="dash-card" aria-labelledby="overview-archive-title"><div class="dash-panel-head"><h2 id="overview-archive-title">媒体档案</h2><a href="#items">查看媒体墙 →</a></div><div class="dash-media" data-dash="media">尚未收到数据</div><p class="dash-note" data-dash="media-updated">媒体摘要最多缓存 15 秒；NFO 是元数据真源。</p></section>
      <section class="dash-card" aria-labelledby="overview-libraries-title">
        <div class="dash-panel-head"><h2 id="overview-libraries-title">媒体库状态</h2><a href="#libraries">管理媒体库 →</a></div>
        <div class="dash-library-foot"><p id="overview-scan" class="dash-note" role="status"></p><button type="button" id="overview-library-refresh" class="btn">刷新库状态</button></div>
        <div id="overview-library-list" aria-live="polite">正在读取媒体库…</div>
      </section>
      </div>
      <div class="dash-panel" id="dash-panel-trends" role="tabpanel" aria-labelledby="dash-tab-trends" tabindex="0" hidden>
      <header class="dash-section-head dash-full">
        <div><h2>运行观测</h2><p class="dash-update"><span class="dash-state" data-dash="state" role="status" aria-live="polite">正在获取运行快照…</span><span data-dash="updated">尚未收到数据</span></p></div>
        <div class="dash-toolbar"><details class="dash-options"><summary data-dash="window-label">15 分钟</summary><div class="dash-controls" role="group" aria-label="统计窗口">${[5, 15, 60].map(value => `<button type="button" class="btn" data-window="${value}" aria-pressed="${value === 15}">${value} 分钟</button>`).join('')}</div></details><button type="button" class="btn" data-dash="refresh">刷新</button><button type="button" class="btn" data-dash="pause" aria-pressed="false">暂停更新</button></div>
      </header>
      <div class="dash-kpis dash-full">${[['p95', 'P95 请求延迟', 'ms'], ['requests', '窗口请求量', '次'], ['errors', '服务端错误', '次 / 5xx'], ['heap', 'Go 堆已分配', 'MiB']].map(([key, name, unit]) => `<article class="dash-card dash-kpi dash-kpi-${key}"><h3>${name}</h3><p><strong data-dash="${key}">—</strong><span>${unit}</span></p></article>`).join('')}</div>
      <div class="dash-trends dash-full" data-dash="trends" data-selected-chart="traffic">
        <div class="dash-chart-options" role="group" aria-label="趋势图">
          <button type="button" class="btn" data-chart="traffic" aria-controls="dash-chart-traffic" aria-pressed="true">流量</button>
          <button type="button" class="btn" data-chart="latency" aria-controls="dash-chart-latency" aria-pressed="false">延迟</button>
        </div>
        <section class="dash-card" id="dash-chart-traffic" aria-labelledby="dash-traffic-title"><div class="dash-panel-head"><div><p class="dash-kicker">TRAFFIC</p><h3 id="dash-traffic-title">请求与服务端错误</h3></div><span>次 / 分钟</span></div><div class="dash-legend"><span class="dash-key dash-key-blue">请求</span><span class="dash-key dash-key-amber">5xx 错误</span></div><div class="dash-chart" data-dash="traffic">尚未收到数据</div></section>
        <section class="dash-card" id="dash-chart-latency" aria-labelledby="dash-latency-title"><div class="dash-panel-head"><div><p class="dash-kicker">LATENCY</p><h3 id="dash-latency-title">请求耗时分位数</h3></div><span>毫秒 / 桶上界</span></div><div class="dash-legend"><span class="dash-key dash-key-cyan">P95</span><span class="dash-key dash-key-muted">P50 · 虚线</span></div><div class="dash-chart" data-dash="latency">尚未收到数据</div></section>
      </div>
      <details class="dash-card dash-full dash-data disclosure"><summary class="disclosure-summary">查看逐分钟数据表与统计口径</summary><div class="disclosure-body"><p class="dash-note">统计仅覆盖 JSON 控制面；流媒体、图片、静态资源、健康检查与监控自身请求不参与统计。P95 表示约 95% 请求落在该桶上界内，不是平均耗时。启动前无观测、无延迟样本显示“—”；超过 60 秒的分位数显示 &gt;60,000 ms。进程重启后历史清空，最多保留 60 分钟。</p><p data-dash="window-info" class="dash-note">等待服务端窗口信息。</p><p class="dash-note">Go 堆已分配 · 非进程 RSS / 内存上限。</p><p class="dash-note" data-dash="p95-note"></p><p class="dash-note" data-dash="requests-note"></p><p class="dash-note" data-dash="errors-note"></p><div class="table-wrap" tabindex="0" role="region" aria-labelledby="dash-samples-caption"><table class="dash-table"><caption id="dash-samples-caption" class="sr-only">所选窗口逐分钟监控样本</caption><thead><tr><th scope="col">分钟</th><th scope="col">请求</th><th scope="col">4xx</th><th scope="col">5xx</th><th scope="col">P50 ms</th><th scope="col">P95 ms</th></tr></thead><tbody data-dash="samples"><tr><td colspan="6">尚未收到数据</td></tr></tbody></table></div></div></details>
      </div>
      <div class="dash-panel" id="dash-panel-services" role="tabpanel" aria-labelledby="dash-tab-services" tabindex="0" hidden>
      <header class="dash-section-head dash-full"><div><h2>服务状态</h2><p id="service-status-note" class="dash-note" role="status">正在读取服务快照…</p></div><button type="button" id="service-status-refresh" class="btn">刷新服务状态</button></header>
      <div id="overview-service-cards" class="dash-service-cards"></div>
      <section class="dash-card dash-full dash-runtime-card" aria-labelledby="dash-runtime-title"><div class="dash-panel-head"><h2 id="dash-runtime-title">Go 运行时</h2><span data-dash="uptime">—</span></div><dl class="dash-runtime" data-dash="runtime"><div><dt>运行指标</dt><dd>—</dd></div></dl></section>
      </div>
      <footer class="dash-full dash-footer"><nav aria-label="监控快捷入口"><a href="#libraries">媒体库</a><a href="#scrape">媒体入库</a><a href="#logs">运行日志</a><a href="#settings">服务设置</a><a href="#scheduled">计划与执行记录 →</a></nav></footer>
    </section>`;
    const root = host.querySelector('.dashboard');
    const node = name => root.querySelector(`[data-dash="${name}"]`);
    const text = (name, value) => { const target = node(name); if (target.textContent !== String(value)) target.textContent = String(value); };
    const html = (name, value) => { const target = node(name); if (target.innerHTML !== value) target.innerHTML = value; };
    const current = () => active && host.isConnected && isCurrent();
    const status = (value, stale = true) => {
      text('state', value);
      root.classList.toggle('is-stale', stale);
      text('summary-note', stale ? `媒体统计：${value}` : mediaWarning);
    };
    const tablist = node('tabs');
    const tabs = [...root.querySelectorAll('[role="tab"]')];
    const setTabStop = target => tabs.forEach(tab => { tab.tabIndex = tab === target ? 0 : -1; });
    tablist.addEventListener('focusout', event => {
      if (!tablist.contains(event.relatedTarget)) setTabStop(tabs.find(tab => tab.getAttribute('aria-selected') === 'true'));
    });
    tabs.forEach((tab, index) => {
      tab.addEventListener('click', () => {
        setTabStop(tab);
        tabs.forEach(item => {
          item.setAttribute('aria-selected', String(item === tab));
          root.querySelector(`#${item.getAttribute('aria-controls')}`).hidden = item !== tab;
        });
      });
      tab.addEventListener('keydown', event => {
        const direction = { ArrowRight: 1, ArrowLeft: -1 }[event.key];
        const next = event.key === 'Home' ? tabs[0] : event.key === 'End' ? tabs.at(-1) : direction ? tabs[(index + direction + tabs.length) % tabs.length] : null;
        if (!next) return;
        event.preventDefault();
        setTabStop(next);
        next.focus();
      });
    });
    const chartButtons = root.querySelectorAll('[data-chart]');
    chartButtons.forEach(button => button.addEventListener('click', () => {
      node('trends').dataset.selectedChart = button.dataset.chart;
      chartButtons.forEach(item => item.setAttribute('aria-pressed', String(item === button)));
    }));
    function patch(data) {
      snapshot = data;
      root.dataset.dashWindow = String(data.window_minutes);
      text('p95', latency(data.requests.p95_ms, data.requests.p95_overflow));
      text('p95-note', data.requests.total === 0 ? '窗口内暂无延迟样本' : '直方图桶上界估计 · 非平均值');
      text('requests', count(data.requests.total)); text('requests-note', `${decimal(data.requests.rate_per_second)} 次 / 秒 · 实际采样 ${decimal(data.requests.sampled_seconds)} 秒`);
      text('errors', count(data.requests.errors_5xx)); text('errors-note', data.requests.total > 0 ? `${decimal(data.requests.errors_5xx / data.requests.total * 100)}% 请求 · 4xx ${count(data.requests.errors_4xx)}` : '窗口内无请求 · 不推断健康状态');
      text('heap', decimal(data.runtime.heap_alloc_bytes / 1048576));
      text('updated', `快照 ${clock(data.generated_at)}`);
      text('window-info', `窗口 ${clock(data.window_start)} — ${clock(data.window_end)} · ${data.window_minutes} 分钟 · 浏览器本地时间 · 实例 ${data.instance_id}`);
      html('traffic', chart(data.series, [{ key: 'requests', tone: 'blue' }, { key: 'errors_5xx', tone: 'amber', dashed: true }], '次', '逐分钟请求与 5xx 错误趋势', node('traffic').getBoundingClientRect?.().width || 646));
      html('latency', chart(data.series, [{ key: 'p95_ms', tone: 'cyan' }, { key: 'p50_ms', tone: 'muted', dashed: true }], '毫秒', '逐分钟 P95 与 P50 延迟趋势', node('latency').getBoundingClientRect?.().width || 646));
      html('samples', data.series.map(point => `<tr><th scope="row">${escape(clock(point.start))}${point.observed ? '' : ' · 无观测'}</th><td>${count(point.requests)}</td><td>${count(point.errors_4xx)}</td><td>${count(point.errors_5xx)}</td><td>${latency(point.p50_ms, point.p50_overflow)}</td><td>${latency(point.p95_ms, point.p95_overflow)}</td></tr>`).join(''));
      if (mediaInstance !== data.instance_id) { mediaSnapshot = null; mediaInstance = data.instance_id; }
      const media = data.media;
      const completeMedia = media && ['success', 'manual', 'pending', 'total', 'libraries'].every(key => finite(media[key]));
      const staleMedia = !completeMedia || media.available === false || media.stale === true;
      if (completeMedia) mediaSnapshot = media;
      text('total-count', count(mediaSnapshot?.total));
      text('pending-count', count(mediaSnapshot?.pending));
      if (mediaSnapshot) {
        html('media', [['success', '已刮削'], ['manual', '手动录入'], ['pending', '待处理'], ['libraries', '媒体库']].map(([key, label]) => `<div><strong>${count(mediaSnapshot[key])}</strong><span>${label}</span></div>`).join(''));
        text('media-updated', `${staleMedia ? '摘要已过期 · 保留上次数据 · ' : ''}共 ${count(mediaSnapshot.total)} 部 · 摘要 ${clock(mediaSnapshot.updated_at)} · 最多缓存 15 秒`);
      } else {
        html('media', '<p class="dash-note">暂无可用媒体摘要</p>');
        text('media-updated', '媒体摘要读取失败；请求统计与 Go 运行时仍独立更新，不将未知计数显示为零。');
      }
      mediaWarning = !staleMedia ? '' : mediaSnapshot ? '媒体统计已过期，显示上次数据。' : '媒体统计暂不可用。';
      node('media-updated').classList.toggle('dash-warning', staleMedia);
      text('uptime', `运行 ${duration(data.runtime.uptime_seconds)}`);
      html('runtime', [['Goroutines', count(data.runtime.goroutines)], ['Go 堆使用', `${decimal(data.runtime.heap_inuse_bytes / 1048576)} MiB`], ['Go 向系统申请', `${decimal(data.runtime.go_sys_bytes / 1048576)} MiB`], ['GC 次数', count(data.runtime.num_gc)]].map(([key, value]) => `<div><dt>${key}</dt><dd>${value}</dd></div>`).join(''));
    }
    function cancelRead() {
      serial++; reading = false;
      if (timer !== null) global.clearTimeout(timer); timer = null;
      if (request) { request.abort(); request = null; }
      if (cancelDeadline) { cancelDeadline(); cancelDeadline = null; }
      node('refresh').disabled = false;
    }
    function schedule() {
      if (current() && !paused && !doc.hidden) timer = global.setTimeout(() => read(false), Math.min(30000, 5000 * Math.pow(2, Math.min(failures, 3))));
    }
    async function read(manual) {
      if (!current()) { stop(); return; }
      if (reading || doc.hidden || (!manual && paused)) return;
      if (timer !== null) global.clearTimeout(timer); timer = null;
      reading = true; node('refresh').disabled = true;
      const id = ++serial, selected = minutes, controller = new global.AbortController(); request = controller;
      let timeout;
      const deadline = new Promise((_, reject) => {
        cancelDeadline = () => { global.clearTimeout(timeout); reject(new Error('读取已取消')); };
        timeout = global.setTimeout(() => { controller.abort(); reject(new Error('读取超时')); }, 10000);
      });
      try {
        const data = await Promise.race([apiRequest(`/dashboard?window=${selected}m`, { signal: controller.signal }), deadline]);
        if (!current() || id !== serial) return;
        if (!validSnapshot(data, selected)) throw new Error('监控响应格式不完整');
        patch(data); failures = 0;
        status(paused ? '已暂停 · 显示当前快照' : '快照已更新 · 每 5 秒读取', paused);
      } catch (error) {
        if (!current() || id !== serial) return;
        failures++;
        if (error.status === 401 || error.status === 403) { paused = true; node('pause').setAttribute('aria-pressed', 'true'); text('pause', '恢复更新'); status('读取受限 · 自动更新已停止'); }
        else status(`${snapshot ? '数据已过期 · 保留上次快照' : '监控暂不可用 · 尚无数据'} · ${error.message === '读取超时' ? '读取超时' : '读取失败'}${paused ? '' : '，将退避重试'}`);
      } finally {
        global.clearTimeout(timeout);
        if (id === serial) { request = null; cancelDeadline = null; reading = false; node('refresh').disabled = false; schedule(); }
      }
    }
    const onVisibility = () => {
      if (!current()) { stop(); return; }
      cancelRead();
      if (paused) return;
      if (doc.hidden) status('页面在后台 · 已停止读取');
      else void read(false);
    };
    function leaveFullscreen() {
      if (doc.fullscreenElement === root && typeof doc.exitFullscreen === 'function') Promise.resolve(doc.exitFullscreen()).catch(() => {});
    }
    function setWide(value) {
      wide = value;
      root.classList.toggle('is-wide', value); doc.body.classList.toggle('dashboard-wide', value);
      node('wide').setAttribute('aria-pressed', String(value)); text('wide-label', value ? '退出大屏' : '大屏视图');
      if (!value) { text('feedback', ''); leaveFullscreen(); }
    }
    const onFullscreen = () => { if (wide && !doc.fullscreenElement && !fullscreenPending) setWide(false); };
    const onKey = event => { if (event.key === 'Escape' && wide) { setWide(false); if (current()) node('wide').focus(); } };
    node('wide').addEventListener('click', async () => {
      if (!current()) return;
      if (wide) { setWide(false); return; }
      setWide(true);
      if (typeof root.requestFullscreen !== 'function') { text('feedback', '已切换页面大屏布局；浏览器不支持全屏。'); return; }
      fullscreenPending = true;
      try { await root.requestFullscreen(); if (!current() || !wide) leaveFullscreen(); else text('feedback', '已进入大屏；按 Esc 或“退出大屏”返回。'); }
      catch { if (current() && wide) text('feedback', '浏览器未允许全屏，已使用页面大屏布局；可随时退出。'); }
      finally { fullscreenPending = false; }
    });
    node('pause').addEventListener('click', () => {
      if (!current()) return;
      paused = !paused; cancelRead(); node('pause').setAttribute('aria-pressed', String(paused)); text('pause', paused ? '恢复更新' : '暂停更新');
      if (paused) status('已暂停 · 保留当前快照'); else void read(false);
    });
    node('refresh').addEventListener('click', () => { if (current()) void read(true); });
    root.querySelectorAll('[data-window]').forEach(button => button.addEventListener('click', () => {
      if (!current() || minutes === Number(button.dataset.window)) return;
      minutes = Number(button.dataset.window); cancelRead();
      text('window-label', `${minutes} 分钟`);
      root.querySelectorAll('[data-window]').forEach(item => item.setAttribute('aria-pressed', String(Number(item.dataset.window) === minutes)));
      status(snapshot ? '统计窗口已切换 · 暂留上一窗口快照' : '正在读取所选统计窗口…');
      void read(true);
    }));
    function stop() {
      if (!active) return;
      active = false; resize?.disconnect(); cancelRead(); setWide(false);
      doc.removeEventListener('visibilitychange', onVisibility); doc.removeEventListener('fullscreenchange', onFullscreen); doc.removeEventListener('keydown', onKey);
    }
    let chartWidth = '';
    const resize = typeof global.ResizeObserver === 'function' ? new global.ResizeObserver(() => {
      const width = [node('traffic').clientWidth, node('latency').clientWidth].join(':');
      if (width !== chartWidth) { chartWidth = width; if (current() && snapshot) global.requestAnimationFrame(() => { if (current()) patch(snapshot); }); }
    }) : null;
    resize?.observe(node('traffic'));
    resize?.observe(node('latency'));
    doc.addEventListener('visibilitychange', onVisibility); doc.addEventListener('fullscreenchange', onFullscreen); doc.addEventListener('keydown', onKey);
    if (doc.hidden) status('页面在后台 · 尚未读取'); else void read(false);
    return stop;
  }
  global.mountDashboard = mountDashboard;
  global.EmbyDashboard = Object.freeze({ validSnapshot, chart, count, latency, duration });
})(globalThis);

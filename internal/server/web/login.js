let token = localStorage.getItem('emby_token');
const root = document.querySelector('#auth-root');
const esc = value => String(value ?? '').replace(/[&<>'"]/g, char => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;' }[char]));

async function status() {
  const response = await fetch('/api/auth/status');
  if (!response.ok) throw new Error('无法读取初始化状态');
  return response.json();
}

let mode = 'login';

function render(nextMode, error = '') {
  mode = nextMode;
  const initializing = mode === 'initialize';
  const copy = initializing
    ? '首次使用，请创建本机管理员账户并妥善保存密码。'
    : '使用管理员账户登录媒体控制台。';
  document.title = `${initializing ? '初始化' : '登录'} · Emby-go`;
  root.innerHTML = `
    <section class="auth-card">
      <strong class="auth-brand"><span class="brand-mark" aria-hidden="true"></span>Emby-go</strong>
      <h1>${initializing ? '建立管理员账户' : '欢迎回来'}</h1>
      <p class="auth-copy">${copy}</p>
      <form id="auth-form" class="auth-form" data-mode="${initializing ? 'initialize' : 'login'}">
        <div class="field">
          <label for="auth-user">管理员账号</label>
          <input id="auth-user" name="Username" autocomplete="username" minlength="3" required autofocus placeholder="至少 3 个字符">
        </div>
        <div class="field">
          <label for="auth-pw">密码</label>
          <input id="auth-pw" name="Pw" type="password" autocomplete="${initializing ? 'new-password' : 'current-password'}" minlength="9" required${initializing ? ' aria-describedby="auth-pw-hint"' : ''} placeholder="至少 9 个字符">
          ${initializing ? '<p class="hint" id="auth-pw-hint">至少 9 个字符；建议 12 位以上并混用字符。</p>' : ''}
        </div>
        ${initializing ? `
        <div class="field">
          <label for="auth-confirm">确认密码</label>
          <input id="auth-confirm" name="confirm" type="password" autocomplete="new-password" required placeholder="再次输入密码">
        </div>
        <div class="field">
          <label for="auth-code">初始化验证码</label>
          <input id="auth-code" name="Code" autocomplete="one-time-code" placeholder="部署设置 setup_code 时必填">
          <p class="hint">公网或共享环境请先在配置中设置 setup_code，防止他人抢先初始化。</p>
        </div>` : ''}
        <p class="auth-error" role="alert">${esc(error)}</p>
        <button id="auth-submit" class="btn btn-accent" type="submit">${initializing ? '完成初始化' : '登录管理后台'}</button>
      </form>
      <p class="auth-note">观看影片请使用 Emby 客户端。</p>
    </section>`;

  const form = document.querySelector('#auth-form');
  form.addEventListener('submit', event => submit(event, initializing));
  if (initializing) document.querySelector('#auth-user')?.focus();
}

function setAuthError(message) {
  const node = document.querySelector('.auth-error');
  if (node) node.textContent = message || '';
}

// setAuthBusy 只切换禁用态与按钮文案，不重建表单，避免清空已输入内容。
function setAuthBusy(busy) {
  const form = document.querySelector('#auth-form');
  if (!form) return;
  form.querySelectorAll('input, button').forEach(element => { element.disabled = busy; });
  const button = form.querySelector('#auth-submit') || form.querySelector('button[type="submit"]');
  if (!button) return;
  button.textContent = busy ? '请稍候…' : (form.dataset.mode === 'initialize' ? '完成初始化' : '登录管理后台');
}

async function submit(event, initializing) {
  event.preventDefault();
  const data = Object.fromEntries(new FormData(event.target));
  setAuthError('');
  if (initializing && data.Pw !== data.confirm) {
    setAuthError('两次输入的密码不一致');
    document.querySelector('#auth-pw')?.focus();
    return;
  }
  setAuthBusy(true);
  const path = initializing ? '/api/auth/initialize' : '/Users/AuthenticateByName';
  const payload = { Username: data.Username, Pw: data.Pw };
  if (initializing && data.Code) payload.Code = data.Code;
  try {
    const response = await fetch(path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    });
    if (!response.ok) {
      let message = '请求失败';
      try { message = (await response.json()).error || message; } catch { /* ignore */ }
      setAuthBusy(false);
      setAuthError(message);
      document.querySelector('#auth-pw')?.focus();
      return;
    }
    if (initializing) {
      render('login', '初始化完成，请使用新账户登录');
      return;
    }
    let result;
    try { result = await response.json(); }
    catch { throw new Error('登录响应无效，请重试或检查服务状态'); }
    if (!result || typeof result !== 'object' || Array.isArray(result) ||
        typeof result.AccessToken !== 'string' || !result.AccessToken.trim()) {
      throw new Error('登录响应无效，请重试或检查服务状态');
    }
    // Web 管理界面只对管理员开放；普通用户仍可用同一账户登录 Emby 客户端。
    if (!result.User || !result.User.Policy || !result.User.Policy.IsAdministrator) {
      setAuthBusy(false);
      setAuthError('该账户不是管理员，Web 管理界面仅对管理员开放');
      document.querySelector('#auth-pw')?.focus();
      return;
    }
    token = result.AccessToken;
    localStorage.setItem('emby_token', token);
    window.location.replace('/admin');
  } catch (error) {
    setAuthBusy(false);
    setAuthError(error.message || '网络错误');
  }
}

async function bootLogin() {
  if (token) {
    const requestToken = token;
    try {
      const response = await fetch('/Users/Me', { headers: { 'X-Emby-Token': requestToken } });
      if (localStorage.getItem('emby_token') !== requestToken) return;
      if (response.ok) {
        let dto;
        try { dto = await response.json(); }
        catch { throw new Error('authentication unavailable'); }
        if (localStorage.getItem('emby_token') !== requestToken) return;
        if (!dto || !dto.Policy || !dto.Policy.IsAdministrator) {
          localStorage.removeItem('emby_token');
          token = '';
          render('login', '该账户不是管理员，Web 管理界面仅对管理员开放');
          return;
        }
        window.location.replace('/admin');
        return;
      }
      if (response.status !== 401) throw new Error('authentication unavailable');
      localStorage.removeItem('emby_token');
      token = '';
    } catch {
      if (localStorage.getItem('emby_token') !== requestToken) return;
      root.innerHTML = `<section class="auth-card"><h1>暂时无法验证登录状态</h1><p class="auth-error" role="alert">请检查服务或网络后重试。已保留登录凭据。</p><button id="auth-retry" class="btn btn-accent" type="button">重试验证</button></section>`;
      document.querySelector('#auth-retry').addEventListener('click', event => {
        event.currentTarget.disabled = true;
        bootLogin();
      });
      return;
    }
  }
  try {
    render((await status()).initialized ? 'login' : 'initialize');
  } catch (error) {
    render('login', error.message || '无法连接服务');
  }
}
bootLogin();

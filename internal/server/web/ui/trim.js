import { TrimApp } from './trim-web-app.js'

const AUTH_STATE_STORAGE_KEY = 'lumixsync:fnos-auth-state'
const AUTH_RESULT_STORAGE_KEY = 'lumixsync:fnos-auth-result'
const AUTH_MESSAGE_TYPE = 'lumixsync:auth-result'
const AUTH_CHANNEL_NAME = 'lumixsync-auth'
const DEFAULT_SIDEBAR_GROUPS = ['myFiles', 'team', 'otherShare', 'external', 'remote', 'favorites']

let sdkInstance = null
let runtimeReadyPromise = null

function getSdk(appName = 'lumixsync') {
  if (!sdkInstance) {
    sdkInstance = new TrimApp({ appName })
  }
  return sdkInstance
}

export async function getTrimRuntime(appName = 'lumixsync') {
  const sdk = getSdk(appName)
  if (!runtimeReadyPromise) {
    runtimeReadyPromise = Promise.race([
      sdk.ready().catch(() => {}),
      new Promise((resolve) => setTimeout(resolve, 2000)),
    ])
  }
  await runtimeReadyPromise
  const isWeb = Boolean(sdk.isWeb)
  const isStandaloneWeb = Boolean(sdk.isStandaloneWeb)
  const hostConnected = !isWeb || !isStandaloneWeb
  return { sdk, isWeb, isStandaloneWeb, hostConnected }
}

function createAuthState() {
  const bytes = new Uint8Array(12)
  if (window.crypto && typeof window.crypto.getRandomValues === 'function') {
    window.crypto.getRandomValues(bytes)
  } else {
    for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256)
  }
  const token = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
  const payload = { state: token, ts: Date.now() }
  try {
    localStorage.setItem(AUTH_STATE_STORAGE_KEY, JSON.stringify(payload))
  } catch (err) {
    // ignore storage errors
  }
  return token
}

function normalizeBridgeError(code, msg) {
  switch (Number(code)) {
    case 1:
      return msg || '仅管理员可进行此操作。'
    case 1000001:
      return '登录态已过期，请刷新页面重新登录飞牛 NAS。'
    case 1000002:
      return '应用权限或 API Scope 不足，请检查应用安装状态或联系管理员。'
    case 1000030:
      return '当前路径不支持该操作，请选择其他文件夹。'
    case 1000300:
      return '未找到已安装应用，请确认应用正常运行。'
    case 1000701:
      return '所选路径不存在，请重新选择。'
    case 1003103:
      return '应用权限校验失败，请尝试重新安装应用。'
    case 1003201:
      return '管理员已关闭该应用的普通用户目录授权能力，请联系管理员配置。'
    default:
      return msg || `目录选择失败（错误码 ${code}）。`
  }
}

function isUnsupportedHostError(err) {
  const msg = String(err && err.message ? err.message : err || '').toLowerCase()
  return (
    msg.includes('not available') ||
    msg.includes('not supported') ||
    msg.includes('requires appapi') ||
    msg.includes('not a function') ||
    msg.includes('not found') ||
    msg.includes('timeout') ||
    msg.includes('bridge')
  )
}

function isCancelError(err) {
  const msg = String(err && err.message ? err.message : err || '').toLowerCase()
  return msg === 'cancel' || msg.includes('cancel') || msg.includes('abort')
}

async function runStandaloneAuthFlow(sdk, method, params) {
  const authState = createAuthState()
  const authParams = { ...params, state: authState }

  return new Promise((resolve) => {
    let settled = false
    let channel = null
    const cleanup = () => {
      window.removeEventListener('message', onMessage)
      window.removeEventListener('storage', onStorage)
      if (channel) {
        try { channel.close() } catch (e) { /* ignore */ }
        channel = null
      }
      clearTimeout(timer)
    }
    const finish = (outcome) => {
      if (settled) return
      settled = true
      cleanup()
      resolve(outcome)
    }
    const handleResult = (result) => {
      if (!result || result.state !== authState) return
      if (result.status === 'success') {
        const paths = Array.isArray(result.path) ? result.path.filter(Boolean) : []
        if (paths.length > 0) {
          finish({ status: 'selected', path: paths[0], paths })
        } else {
          finish({ status: 'authorized' })
        }
        return
      }
      if (result.status === 'cancel') {
        finish({ status: 'cancelled' })
        return
      }
      if (result.error === 'access_denied') {
        finish({ status: 'access_denied', message: '仅管理员可进行应用共享目录授权。' })
        return
      }
      finish({ status: 'error', message: '目录授权未完成，请重试或点击刷新授权状态。' })
    }
    const onMessage = (event) => {
      if (event.origin !== window.location.origin) return
      if (!event.data || event.data.type !== AUTH_MESSAGE_TYPE) return
      handleResult(event.data.result)
    }
    const onStorage = (event) => {
      if (event.key !== AUTH_RESULT_STORAGE_KEY || !event.newValue) return
      try {
        handleResult(JSON.parse(event.newValue))
      } catch (e) { /* ignore */ }
    }
    window.addEventListener('message', onMessage)
    window.addEventListener('storage', onStorage)
    if (typeof BroadcastChannel === 'function') {
      try {
        channel = new BroadcastChannel(AUTH_CHANNEL_NAME)
        channel.onmessage = (event) => {
          if (event.data && event.data.type === AUTH_MESSAGE_TYPE) {
            handleResult(event.data.result)
          }
        }
      } catch (e) { /* ignore */ }
    }
    const timer = setTimeout(() => {
      finish({ status: 'timeout', message: '等待飞牛授权窗口超时；若已完成选择，请点击「刷新授权目录」。' })
    }, 180000)

    sdk.openAppAuth(method, authParams, {
      target: '_blank',
      features: 'width=760,height=640',
    }).catch((err) => {
      if (isUnsupportedHostError(err)) {
        finish({ status: 'unsupported' })
      } else {
        finish({ status: 'error', message: (err && err.message) || '无法打开飞牛文件授权页面。' })
      }
    })
  })
}

/**
 * Invokes the native fnOS directory picker & authorization flow.
 * Returns one of:
 * - { status: 'selected', path, paths }
 * - { status: 'cancelled' }
 * - { status: 'unsupported' }  (caller should fall back to built-in directory browser)
 * - { status: 'error', message }
 */
export async function pickFnosDirectory({
  appName = 'lumixsync',
  isAdmin = true,
  basePath = '',
  inFnos = false,
  openApiAvailable = false,
} = {}) {
  const { sdk, isWeb, isStandaloneWeb, hostConnected } = await getTrimRuntime(appName)

  const sharedParams = {
    title: '选择保存目录',
    okText: '确认选择',
    creatable: true,
    sidebarGroup: DEFAULT_SIDEBAR_GROUPS,
  }
  const userParams = {
    ...sharedParams,
    directory: true,
  }

  // Case 1: Running inside fnOS Web iframe or Mobile App WebView host.
  if (hostConnected) {
    const tryUserPicker = async () => {
      try {
        const res = await sdk.pickUserFile(userParams)
        if (!res) return { status: 'cancelled' }
        if (res.code === 0) {
          const paths = Array.isArray(res.data) ? res.data.filter(Boolean) : []
          return paths.length > 0 ? { status: 'selected', path: paths[0], paths } : { status: 'cancelled' }
        }
        return { status: 'error', message: normalizeBridgeError(res.code, res.msg) }
      } catch (err) {
        if (isCancelError(err)) return { status: 'cancelled' }
        if (isUnsupportedHostError(err)) return { status: 'unsupported' }
        return { status: 'error', message: (err && err.message) || '打开飞牛文件选择器失败。' }
      }
    }

    if (isAdmin) {
      try {
        const res = await sdk.pickSharedFile(sharedParams)
        if (!res) return { status: 'cancelled' }
        if (res.code === 0) {
          const paths = Array.isArray(res.data) ? res.data.filter(Boolean) : []
          return paths.length > 0 ? { status: 'selected', path: paths[0], paths } : { status: 'cancelled' }
        }
        // Non-admin user or shared picker denied: fall back to user folder picker.
        if (res.code === 1) {
          return tryUserPicker()
        }
        return { status: 'error', message: normalizeBridgeError(res.code, res.msg) }
      } catch (err) {
        if (isCancelError(err)) return { status: 'cancelled' }
        if (isUnsupportedHostError(err)) return { status: 'unsupported' }
        return { status: 'error', message: (err && err.message) || '打开飞牛文件选择器失败。' }
      }
    }
    return tryUserPicker()
  }

  // Case 2: Standalone browser tab accessing fnOS via Unified Gateway.
  if (isWeb && isStandaloneWeb && inFnos && openApiAvailable) {
    const redirectUri = `${basePath}/auth-callback`
    const method = isAdmin ? 'pickSharedFile' : 'pickUserFile'
    const params = {
      appName,
      sidebarGroup: DEFAULT_SIDEBAR_GROUPS,
      redirectUri,
      ...(method === 'pickUserFile' ? { directory: true } : {}),
    }
    const outcome = await runStandaloneAuthFlow(sdk, method, params)
    if (outcome.status === 'access_denied' && method === 'pickSharedFile') {
      return runStandaloneAuthFlow(sdk, 'pickUserFile', {
        appName,
        directory: true,
        sidebarGroup: DEFAULT_SIDEBAR_GROUPS,
        redirectUri,
      })
    }
    if (outcome.status === 'timeout') {
      return { status: 'error', message: outcome.message, openedStandalone: true }
    }
    return outcome
  }

  return { status: 'unsupported' }
}

export async function authorizeFnosDirectory({
  path,
  appName = 'lumixsync',
  isAdmin = true,
  basePath = '',
  inFnos = false,
  openApiAvailable = false,
} = {}) {
  if (!path) return { status: 'error', message: '目录路径为空。' }
  const { sdk, isWeb, isStandaloneWeb, hostConnected } = await getTrimRuntime(appName)

  if (hostConnected) {
    const tryUserAuth = async () => {
      try {
        const res = await sdk.authorizeUserFile(path)
        if (!res) return { status: 'cancelled' }
        if (res.code === 0) return { status: 'authorized', path }
        return { status: 'error', message: normalizeBridgeError(res.code, res.msg) }
      } catch (err) {
        if (isCancelError(err)) return { status: 'cancelled' }
        if (isUnsupportedHostError(err)) return { status: 'unsupported' }
        return { status: 'error', message: (err && err.message) || '重新授权失败。' }
      }
    }
    if (isAdmin) {
      try {
        const res = await sdk.authorizeSharedFile(path)
        if (!res) return { status: 'cancelled' }
        if (res.code === 0) return { status: 'authorized', path }
        if (res.code === 1) return tryUserAuth()
        return { status: 'error', message: normalizeBridgeError(res.code, res.msg) }
      } catch (err) {
        if (isCancelError(err)) return { status: 'cancelled' }
        if (isUnsupportedHostError(err)) return { status: 'unsupported' }
        return { status: 'error', message: (err && err.message) || '重新授权失败。' }
      }
    }
    return tryUserAuth()
  }

  if (isWeb && isStandaloneWeb && inFnos && openApiAvailable) {
    const redirectUri = `${basePath}/auth-callback`
    const method = isAdmin ? 'authorizeSharedFile' : 'authorizeUserFile'
    const outcome = await runStandaloneAuthFlow(sdk, method, { appName, path, redirectUri })
    if (outcome.status === 'access_denied' && method === 'authorizeSharedFile') {
      return runStandaloneAuthFlow(sdk, 'authorizeUserFile', { appName, path, redirectUri })
    }
    return outcome
  }
  return { status: 'unsupported' }
}

export async function openInFileManager(path, appName = 'lumixsync') {
  if (!path) return false
  const { sdk, hostConnected } = await getTrimRuntime(appName)
  if (!hostConnected) return false
  try {
    await sdk.openFileManager(path)
    return true
  } catch (err) {
    return false
  }
}

export async function openFnosAppSetting(appName = 'lumixsync') {
  const { sdk, hostConnected } = await getTrimRuntime(appName)
  if (!hostConnected) return false
  try {
    await sdk.openAppSetting()
    return true
  } catch (err) {
    return false
  }
}

export async function setHostTitle(title, appName = 'lumixsync') {
  if (title) document.title = title
  const { sdk, hostConnected } = await getTrimRuntime(appName)
  if (!hostConnected) return false
  try {
    await sdk.setTitle(title)
    return true
  } catch (err) {
    return false
  }
}

export async function setHostExitTips(params, appName = 'lumixsync') {
  const { sdk, hostConnected } = await getTrimRuntime(appName)
  if (!hostConnected) return false
  try {
    if (params && (params.title || params.content)) {
      await sdk.setExitPageTips(params)
    } else {
      await sdk.setExitPageTips()
    }
    return true
  } catch (err) {
    return false
  }
}

/**
 * Connects to fnOS host platform configuration (theme & language) and listens for
 * live updates in Web iframe hosts (isWeb === true && isStandaloneWeb === false).
 */
export async function initFnosHostIntegration({ appName = 'lumixsync', onTheme, onLanguage } = {}) {
  const { sdk, isWeb, isStandaloneWeb, hostConnected } = await getTrimRuntime(appName)
  if (!hostConnected) {
    return { hostConnected: false, platform: null, dispose: () => {} }
  }

  let platform = null
  try {
    platform = await sdk.getPlatformConfig()
    if (platform && (platform.theme === 'dark' || platform.theme === 'light') && onTheme) {
      onTheme(platform.theme)
    }
    if (platform && platform.language && onLanguage) {
      onLanguage(platform.language)
    }
  } catch (err) {
    // Older host versions without getPlatformConfig fall back gracefully.
  }

  let themeListener = null
  let languageListener = null
  if (isWeb === true && isStandaloneWeb === false) {
    if (onTheme) {
      themeListener = (nextTheme) => {
        if (nextTheme === 'dark' || nextTheme === 'light') onTheme(nextTheme)
      }
      try { await sdk.$on('os/theme', themeListener) } catch (err) { themeListener = null }
    }
    if (onLanguage) {
      languageListener = (nextLang) => {
        if (typeof nextLang === 'string' && nextLang.trim()) onLanguage(nextLang.trim())
      }
      try { await sdk.$on('os/language', languageListener) } catch (err) { languageListener = null }
    }
  }

  const dispose = () => {
    if (themeListener) {
      try { sdk.$off('os/theme', themeListener) } catch (e) { /* ignore */ }
      themeListener = null
    }
    if (languageListener) {
      try { sdk.$off('os/language', languageListener) } catch (e) { /* ignore */ }
      languageListener = null
    }
  }

  return { hostConnected: true, platform, dispose }
}

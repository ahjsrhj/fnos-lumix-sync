import assert from 'node:assert/strict'
import test from 'node:test'

globalThis.window = { Vue: { reactive: (value) => value } }
globalThis.location = { pathname: '/' }

const { useLumixApi } = await import('./web/ui/api.js')

function deferred() {
  let resolve
  let reject
  const promise = new Promise((resolvePromise, rejectPromise) => {
    resolve = resolvePromise
    reject = rejectPromise
  })
  return { promise, resolve, reject }
}

function jsonResponse(body, ok = true, status = 200) {
  return {
    ok,
    status,
    async json() {
      return body
    },
    async text() {
      return ok ? '' : JSON.stringify(body)
    },
  }
}

const pairingIdle = { state: 'idle', message: '', paired: false, connected: false }
const pairingDiscovering = { state: 'discovering', message: '', paired: false, connected: false }
const taskIdle = { state: 'idle', discovered: 0, completed: 0, skipped: 0, failed: 0, autoDisconnected: false }
const taskRunning = { state: 'running', startedAt: '2026-12-23T10:00:00Z', discovered: 0, completed: 0, skipped: 0, failed: 0, autoDisconnected: false }

test('refresh drops a stale pairing snapshot after a pairing write', async () => {
  const stalePairing = deferred()
  let pairingGets = 0
  globalThis.fetch = (url, options = {}) => {
    if (url === '/health') return Promise.resolve(jsonResponse({ status: 'ok', version: 'test' }))
    if (url === '/api/task') return Promise.resolve(jsonResponse(taskIdle))
    if (url === '/api/pairing?action=start' && options.method === 'POST') {
      return Promise.resolve(jsonResponse(pairingDiscovering))
    }
    if (url === '/api/pairing') {
      pairingGets += 1
      return pairingGets === 1
        ? stalePairing.promise
        : Promise.resolve(jsonResponse(pairingDiscovering))
    }
    throw new Error(`unexpected request: ${url}`)
  }

  const client = useLumixApi()
  const staleRefresh = client.refresh()
  const action = await client.pairingAction('start')
  assert.equal(action.ok, true)
  assert.equal(client.pairing.state, 'discovering')

  stalePairing.resolve(jsonResponse(pairingIdle))
  const refreshResult = await staleRefresh
  assert.equal(refreshResult.pairingOk, false)
  assert.equal(client.pairing.state, 'discovering')
})

test('refresh keeps the response from the newest poll', async () => {
  const olderPairing = deferred()
  let pairingGets = 0
  globalThis.fetch = (url) => {
    if (url === '/health') return Promise.resolve(jsonResponse({ status: 'ok', version: 'test' }))
    if (url === '/api/task') return Promise.resolve(jsonResponse(taskIdle))
    if (url === '/api/pairing') {
      pairingGets += 1
      return pairingGets === 1
        ? olderPairing.promise
        : Promise.resolve(jsonResponse(pairingDiscovering))
    }
    throw new Error(`unexpected request: ${url}`)
  }

  const client = useLumixApi()
  const olderRefresh = client.refresh()
  const newerResult = await client.refresh()
  assert.equal(newerResult.pairingOk, true)
  assert.equal(client.pairing.state, 'discovering')

  olderPairing.resolve(jsonResponse(pairingIdle))
  const olderResult = await olderRefresh
  assert.equal(olderResult.pairingOk, false)
  assert.equal(client.pairing.state, 'discovering')
})

test('refresh drops a stale task snapshot after a task write', async () => {
  const staleTask = deferred()
  let taskGets = 0
  globalThis.fetch = (url, options = {}) => {
    if (url === '/health') return Promise.resolve(jsonResponse({ status: 'ok', version: 'test' }))
    if (url === '/api/pairing') return Promise.resolve(jsonResponse(pairingIdle))
    if (url === '/api/task?action=start' && options.method === 'POST') {
      return Promise.resolve(jsonResponse(taskRunning))
    }
    if (url === '/api/task') {
      taskGets += 1
      return taskGets === 1
        ? staleTask.promise
        : Promise.resolve(jsonResponse(taskRunning))
    }
    throw new Error(`unexpected request: ${url}`)
  }

  const client = useLumixApi()
  const staleRefresh = client.refresh()
  const result = await client.startTask({})
  assert.equal(result.ok, true)
  assert.equal(client.task.state, 'running')

  staleTask.resolve(jsonResponse(taskIdle))
  const refreshResult = await staleRefresh
  assert.equal(refreshResult.taskOk, false)
  assert.equal(client.task.state, 'running')
})

test('refresh reports partial success without applying a failed task snapshot', async () => {
  globalThis.fetch = (url) => {
    if (url === '/health') return Promise.resolve(jsonResponse({ status: 'ok', version: 'test' }))
    if (url === '/api/pairing') return Promise.resolve(jsonResponse(pairingDiscovering))
    if (url === '/api/task') return Promise.resolve(jsonResponse('task unavailable', false, 503))
    throw new Error(`unexpected request: ${url}`)
  }

  const client = useLumixApi()
  const result = await client.refresh()
  assert.deepEqual(result, { healthOk: true, pairingOk: true, taskOk: false })
  assert.equal(client.pairing.state, 'discovering')
  assert.equal(client.task.state, 'idle')
})

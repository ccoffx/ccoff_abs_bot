const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { DatabaseSync } = require('node:sqlite')
const test = require('node:test')
const vm = require('node:vm')

const source = readFileSync(`${__dirname}/listening-days.cjs`, 'utf8')

test('listening aggregates require one day and seek past large dated and undated histories', async () => {
  const db = new DatabaseSync(':memory:')
  try {
    db.exec(`CREATE TABLE playbackSessions (userId TEXT, date TEXT, mediaMetadata TEXT, timeListening INTEGER, updatedAt TEXT NOT NULL);
             CREATE INDEX bot_playback_sessions_user_day ON playbackSessions (userId, date);
             CREATE INDEX bot_playback_sessions_undated_updated ON playbackSessions (userId, julianday(updatedAt)) WHERE date IS NULL OR date = '';
             WITH RECURSIVE history(num) AS (SELECT 1 UNION ALL SELECT num + 1 FROM history WHERE num < 50000)
             INSERT INTO playbackSessions SELECT 'target', CASE WHEN num % 2 = 0 THEN '2026-10-01' ELSE NULL END,
               '{"title":"Old book"}', 1, '2026-10-01 00:00:00.000 +00:00' FROM history;`)
    const insert = db.prepare('INSERT INTO playbackSessions VALUES (?, ?, ?, ?, ?)')
    for (const [user, day, metadata, seconds, updatedAt = '2026-12-01 00:00:00.000 +00:00'] of [
      ['target', '2026-11-22', '{"title":"Book"}', -60],
      ['target', '2026-11-29', '{"title":"Book"}', 60],
      ['target', '2026-11-29', '{"title":"Book"}', 120.5],
      ['target', '2026-11-29', '{"title":"Book"}', 0],
      ['target', '2026-11-29', '{"title":"Book"}', null],
      ['target', '2026-11-29', '{"title":"Book"}', -5],
      ['target', '2026-11-29', '{"title":"Book"}', 'bad seconds'],
      ['target', '2026-11-29', '{"title":"Invalid only"}', -12],
      ['target', '2026-11-29', '{"title":""}', -15],
      ['target', '2026-11-29', '{bad metadata', 60],
      ['target', '2026-11-30', '{"title":"Book"}', 3600],
      ['another', '2026-11-29', '{"title":"Book"}', 60],
      ['target', null, '{"title":"Book"}', 30, '2026-11-28 16:00:00.000 +00:00'],
      ['target', '', '{"title":"Book"}', 45, '2026-11-29 15:59:59.999'],
      ['target', '', '{"title":"Book"}', -5, '2026-11-29T23:59:59.999+08:00'],
      ['target', null, '{"title":"Book"}', 1000, '2026-11-28T15:59:59.999Z'],
      ['target', '', '{"title":"Book"}', 1000, '2026-11-29T16:00:00.000Z'],
      ['target', null, '{"title":"Book"}', -50, '2026-11-29T16:00:00.000Z'],
      ['target', null, '{"title":"Book"}', 1000, 'invalid timestamp'],
      ['another', '', '{"title":"Book"}', 1000, '2026-11-28T16:00:00.000Z']
    ]) insert.run(user, day, metadata, seconds, updatedAt)

    const routes = new Map()
    const middleware = function () { return this }
    class Router {
      router = { get: (path, auth, handler) => routes.set(path, { auth, handler }) }
      init() { return 'original init' }
    }
    let queries = 0
    const sequelize = { query(sql, { replacements }) {
      queries++
      const plan = db.prepare(`EXPLAIN QUERY PLAN ${sql}`).all(replacements)
      assert.ok(plan.some(({ detail }) => /SEARCH playbackSessions USING INDEX bot_playback_sessions_user_day \(userId=\? AND date=\?\)/.test(detail)))
      if ('start' in replacements) {
        assert.ok(plan.some(({ detail }) => /SEARCH playbackSessions USING INDEX bot_playback_sessions_undated_updated \(userId=\? AND <expr>>\? AND <expr><\?\)/.test(detail)))
      }
      assert.ok(plan.every(({ detail }) => !/SCAN playbackSessions/.test(detail)))
      return db.prepare(sql).all(replacements)
    } }
    const moduleStub = { _load: () => Router, createRequire: () => (name) => {
      if (name === './Database') return { sequelize }
      assert.equal(name, './controllers/UserController')
      return { middleware }
    } }
    vm.runInNewContext(source, { require: () => moduleStub })
    moduleStub._load('./routers/ApiRouter', { filename: '/app/server/Server.js' })
    const router = new Router()
    assert.equal(router.init(), 'original init')
    const route = routes.get('/users/:id/listening-books')
    assert.equal(route.auth(), router)
    assert.ok(routes.has('/users/:id/listening-days'))

    async function request(query, id = 'target', endpoint = route) {
      let status = 200
      let body
      await endpoint.handler({ query, params: { id: 'another' }, reqUser: { id } }, {
        status(code) { status = code; return this },
        json(result) { body = JSON.parse(JSON.stringify(result)) }
      }, (error) => { throw error })
      return { status, body }
    }
    const range = { start: '2026-11-29', end: '2026-11-30' }
    assert.deepEqual(await request(range), {
      status: 200, body: { books: [{ title: 'Book', listenCount: 4, totalTime: 255.5 }], invalidSessions: 4 }
    })
    assert.deepEqual(await request(range, 'empty'), { status: 200, body: { books: [], invalidSessions: 0 } })
    for (const query of [{}, { ...range, start: ['2026-11-29'] }, { ...range, start: '2026-11-31' },
      { ...range, start: '2026-11-28' }, { ...range, start: range.end }]) {
      assert.equal((await request(query)).status, 400)
    }
    const daysRoute = routes.get('/users/:id/listening-days')
    assert.equal(daysRoute.auth(), router)
    assert.deepEqual(await request({ day: '2026-11-29' }, 'target', daysRoute), { status: 200, body: { days: { '2026-11-29': 240.5 } } })
    assert.deepEqual(await request({ day: '2026-11-29' }, 'empty', daysRoute), { status: 200, body: { days: { '2026-11-29': 0 } } })
    for (const query of [{}, { day: '2026-11-31' }, { day: ['2026-11-29'] }]) {
      assert.equal((await request(query, 'target', daysRoute)).status, 400)
    }
    assert.equal(queries, 4)
    db.exec('DROP INDEX bot_playback_sessions_undated_updated')
    await assert.rejects(request(range), /no such index: bot_playback_sessions_undated_updated/)
  } finally {
    db.close()
  }
})

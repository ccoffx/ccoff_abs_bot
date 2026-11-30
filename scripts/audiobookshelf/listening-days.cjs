// Preload into Audiobookshelf alongside its existing NODE_OPTIONS. The new
// route inherits ABS authentication and the standard per-user access check.
const Module = require('node:module')

function parseDay(value) {
  if (typeof value !== 'string' || !/^\d{4}-\d{2}-\d{2}$/.test(value)) return NaN
  const timestamp = Date.parse(value)
  return Number.isFinite(timestamp) && new Date(timestamp).toISOString().slice(0, 10) === value ? timestamp : NaN
}

const load = Module._load
Module._load = function (request, parent, isMain) {
  const ApiRouter = load.call(this, request, parent, isMain)
  if (request !== './routers/ApiRouter' || !parent?.filename.endsWith('/server/Server.js')) {
    return ApiRouter
  }

  const requireFromServer = Module.createRequire(parent.filename)
  const database = requireFromServer('./Database')
  const users = requireFromServer('./controllers/UserController')
  const date = requireFromServer('./libs/dateAndTime')
  const init = ApiRouter.prototype.init
  ApiRouter.prototype.init = function () {
    this.router.get('/users/:id/listening-days', users.middleware.bind(this), async (req, res, next) => {
      const day = req.query.day
      if (day !== undefined && (typeof day !== 'string' || !/^\d{4}-\d{2}-\d{2}$/.test(day))) {
        return res.status(400).json({ error: 'Expected day in YYYY-MM-DD format' })
      }
      const dateFilter = day === undefined ? '' : 'AND date = :day'
      try {
        const rows = await database.sequelize.query(
          `SELECT date, SUM(CAST(timeListening AS REAL)) AS seconds
             FROM playbackSessions
            WHERE userId = :userId AND date IS NOT NULL AND date <> ''
              AND CAST(timeListening AS REAL) > 0 ${dateFilter}
            GROUP BY date`,
          { replacements: { userId: req.reqUser.id, day }, type: 'SELECT' }
        )
        const days = Object.fromEntries(rows.map(({ date, seconds }) => [date, seconds]))
        // A scoped request can distinguish an existing user with no playback
        // from an unavailable query or a user that does not exist.
        if (day !== undefined && days[day] === undefined) days[day] = 0
        return res.json({ days })
      } catch (error) {
        return next(error)
      }
    })
    this.router.get('/users/:id/listening-books', users.middleware.bind(this), async (req, res, next) => {
      const { start, end } = req.query
      const span = parseDay(end) - parseDay(start)
      if (!(span > 0 && span <= 31 * 86400000)) {
        return res.status(400).json({ error: 'Expected YYYY-MM-DD start and exclusive end, within 31 days' })
      }
      try {
        const rows = await database.sequelize.query(
          `WITH candidates AS (
             SELECT mediaMetadata, timeListening, NULL AS fallbackUpdatedAt
               FROM playbackSessions
              WHERE userId = :userId AND date >= :start AND date < :end
             UNION ALL
             SELECT mediaMetadata, timeListening, updatedAt AS fallbackUpdatedAt
               FROM playbackSessions
              WHERE userId = :userId AND date IS NULL
             UNION ALL
             SELECT mediaMetadata, timeListening, updatedAt AS fallbackUpdatedAt
               FROM playbackSessions
              WHERE userId = :userId AND date = ''
           ), scoped AS (
             SELECT CASE WHEN json_valid(mediaMetadata) THEN
                      CASE WHEN json_type(mediaMetadata, '$.title') = 'text' THEN json_extract(mediaMetadata, '$.title') END
                    END AS title,
                    CASE WHEN timeListening IS NULL OR timeListening = 0 THEN 0
                         WHEN typeof(timeListening) IN ('integer', 'real') AND timeListening > 0 AND timeListening < 1e999 THEN timeListening
                         ELSE NULL END AS seconds,
                    fallbackUpdatedAt
               FROM candidates
           )
           SELECT title, COUNT(CASE WHEN seconds > 0 THEN 1 END) AS listenCount,
                  TOTAL(seconds) AS totalTime, COUNT(*) - COUNT(seconds) AS invalidSessions,
                  fallbackUpdatedAt
             FROM scoped
            WHERE title <> ''
            GROUP BY title, fallbackUpdatedAt`,
          { replacements: { userId: req.reqUser.id, start, end }, type: 'SELECT' }
        )
        const books = new Map()
        let invalidSessions = 0
        for (const { title, listenCount, totalTime, invalidSessions: invalid, fallbackUpdatedAt } of rows) {
          if (fallbackUpdatedAt !== null) {
            const utcTimestamp = /(?:Z|[+-]\d{2}:?\d{2})$/i.test(fallbackUpdatedAt) ? fallbackUpdatedAt : `${fallbackUpdatedAt}+00:00`
            const updated = new Date(utcTimestamp)
            if (!Number.isFinite(updated.getTime())) continue
            const day = date.format(updated, 'YYYY-MM-DD')
            if (day < start || day >= end) continue
          }
          invalidSessions += invalid
          if (listenCount <= 0) continue
          const book = books.get(title) || { title, listenCount: 0, totalTime: 0 }
          book.listenCount += listenCount
          book.totalTime += totalTime
          books.set(title, book)
        }
        return res.json({ books: [...books.values()], invalidSessions })
      } catch (error) {
        return next(error)
      }
    })
    return init.call(this)
  }
  return ApiRouter
}

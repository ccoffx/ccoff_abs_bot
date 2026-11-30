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
  const init = ApiRouter.prototype.init
  ApiRouter.prototype.init = function () {
    this.router.get('/users/:id/listening-days', users.middleware.bind(this), async (req, res, next) => {
      const day = req.query.day
      if (!Number.isFinite(parseDay(day))) {
        return res.status(400).json({ error: 'Expected day in YYYY-MM-DD format' })
      }
      try {
        const rows = await database.sequelize.query(
          `SELECT TOTAL(CAST(timeListening AS REAL)) AS seconds
             FROM playbackSessions INDEXED BY bot_playback_sessions_user_day
            WHERE userId = :userId AND date = :day AND CAST(timeListening AS REAL) > 0`,
          { replacements: { userId: req.reqUser.id, day }, type: 'SELECT' }
        )
        return res.json({ days: { [day]: rows[0].seconds } })
      } catch (error) {
        return next(error)
      }
    })
    this.router.get('/users/:id/listening-books', users.middleware.bind(this), async (req, res, next) => {
      const { start, end } = req.query
      const span = parseDay(end) - parseDay(start)
      if (span !== 86400000) {
        return res.status(400).json({ error: 'Expected YYYY-MM-DD start and exclusive end for one day' })
      }
      try {
        const rows = await database.sequelize.query(
          `WITH candidates AS (
             SELECT mediaMetadata, timeListening
               FROM playbackSessions INDEXED BY bot_playback_sessions_user_day
              WHERE userId = :userId AND date = :start
             UNION ALL
             SELECT mediaMetadata, timeListening
               FROM playbackSessions INDEXED BY bot_playback_sessions_undated_updated
              WHERE userId = :userId AND (date IS NULL OR date = '')
                AND julianday(updatedAt) >= julianday(:start, '-8 hours')
                AND julianday(updatedAt) < julianday(:end, '-8 hours')
           ), scoped AS (
             SELECT CASE WHEN json_valid(mediaMetadata) THEN
                      CASE WHEN json_type(mediaMetadata, '$.title') = 'text' THEN json_extract(mediaMetadata, '$.title') END
                    END AS title,
                    CASE WHEN timeListening IS NULL OR timeListening = 0 THEN 0
                         WHEN typeof(timeListening) IN ('integer', 'real') AND timeListening > 0 AND timeListening < 1e999 THEN timeListening
                         ELSE NULL END AS seconds
               FROM candidates
           )
           SELECT title, COUNT(CASE WHEN seconds > 0 THEN 1 END) AS listenCount,
                  TOTAL(seconds) AS totalTime, COUNT(*) - COUNT(seconds) AS invalidSessions
             FROM scoped
            WHERE title <> ''
            GROUP BY title`,
          { replacements: { userId: req.reqUser.id, start, end }, type: 'SELECT' }
        )
        const books = []
        let invalidSessions = 0
        for (const { title, listenCount, totalTime, invalidSessions: invalid } of rows) {
          invalidSessions += invalid
          if (listenCount > 0) books.push({ title, listenCount, totalTime })
        }
        return res.json({ books, invalidSessions })
      } catch (error) {
        return next(error)
      }
    })
    return init.call(this)
  }
  return ApiRouter
}

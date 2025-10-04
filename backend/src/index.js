// Entry point for Express server
require("dotenv").config()
const express = require("express")
const cors = require("cors")
const jwt = require("jsonwebtoken")
const bcrypt = require("bcryptjs")
const { Pool } = require("pg")
const Redis = require("ioredis")
const nodemailer = require("nodemailer")
const rateLimit = require("express-rate-limit")
const { body, query, param, validationResult } = require("express-validator")

const app = express()
app.use(express.json())
app.use(cors({ origin: process.env.CORS_ORIGIN, credentials: true }))

const pool = new Pool({
  host: process.env.PG_HOST,
  port: process.env.PG_PORT,
  user: process.env.PG_USER,
  password: process.env.PG_PASSWORD,
  database: process.env.PG_DATABASE,
})
const redis = new Redis()

// Utility: send email
async function sendEmail(to, subject, text) {
  const transportConfig = {
    host: process.env.EMAIL_HOST,
    port: parseInt(process.env.EMAIL_PORT),
    secure: false,
  }
  if (process.env.EMAIL_USER && process.env.EMAIL_USER !== "null" && process.env.EMAIL_PASS && process.env.EMAIL_PASS !== "null") {
    transportConfig.auth = { user: process.env.EMAIL_USER, pass: process.env.EMAIL_PASS }
  }
  const transporter = nodemailer.createTransport(transportConfig)
  try {
    await transporter.sendMail({ from: process.env.EMAIL_FROM, to, subject, text })
  } catch (e) {
    const reason = e && e.message ? e.message : "unknown error"
    throw new Error(`Email send failed: ${reason}`)
  }
}

// ----- Phase 2: File Management (MVP) -----
const fs = require("fs")
const fsp = require("fs/promises")
const path = require("path")
const multer = require("multer")
const archiver = require("archiver")

const FILE_ROOT = path.resolve(process.env.FILE_ROOT || path.join(process.cwd(), "storage"))

function ensureFileRoot() {
  if (!fs.existsSync(FILE_ROOT)) {
    fs.mkdirSync(FILE_ROOT, { recursive: true })
  }
  const tmpDir = path.join(FILE_ROOT, ".tmp")
  if (!fs.existsSync(tmpDir)) {
    fs.mkdirSync(tmpDir, { recursive: true })
  }
}
ensureFileRoot()

function ensureUserRoot(userId) {
  const userRoot = path.join(FILE_ROOT, String(userId))
  if (!fs.existsSync(userRoot)) {
    fs.mkdirSync(userRoot, { recursive: true })
  }
  return userRoot
}

// Auth middleware (simple JWT check)
function requireAuth(req, res, next) {
  const auth = req.headers.authorization || ""
  const token = auth.startsWith("Bearer ") ? auth.slice(7) : null
  if (!token) return res.status(401).json({ message: "Unauthorized" })
  try {
    req.user = jwt.verify(token, process.env.JWT_SECRET)
    return next()
  } catch (e) {
    return res.status(401).json({ message: "Invalid token" })
  }
}

function requireAdmin(req, res, next) {
  if (!req.user || Number(req.user.role) !== 1) {
    return res.status(403).json({ message: "Admin privileges required" })
  }
  return next()
}

// Validation error handler
function handleValidationErrors(req, res, next) {
  const result = validationResult(req)
  if (result.isEmpty()) return next()
  const fieldErrors = {}
  for (const err of result.array({ onlyFirstError: true })) {
    fieldErrors[err.param] = err.msg
  }
  return res.status(400).json({ message: "Validation failed", errors: fieldErrors })
}

// Rate limiters
const authLimiter = rateLimit({ windowMs: 60 * 1000, max: 5, standardHeaders: true, legacyHeaders: false })
const fileWriteLimiter = rateLimit({ windowMs: 60 * 1000, max: 60, standardHeaders: true, legacyHeaders: false })
const downloadLimiter = rateLimit({ windowMs: 60 * 1000, max: 30, standardHeaders: true, legacyHeaders: false })

// Prevent path traversal, resolve inside FILE_ROOT
function resolveSafe(userId, p = "") {
  const root = ensureUserRoot(userId)
  const target = path.resolve(root, p.replace(/^\/+/, ""))
  if (!target.startsWith(FILE_ROOT)) {
    throw Object.assign(new Error("Invalid path"), { status: 400 })
  }
  return target
}

// Admin-safe resolver allowing admin to specify target user IDs
function resolveSafeFor(req, p = "", overrideUserId) {
  const uid = (overrideUserId && Number(overrideUserId)) || req.user.userId
  return resolveSafe(uid, p)
}

// List files
app.get("/api/files", requireAuth, [query("path").optional().isString(), query("userId").optional().isInt({ min: 1 }), query("limit").optional().isInt({ min: 1, max: 500 }), query("offset").optional().isInt({ min: 0 }), query("sortBy").optional().isIn(["name", "size", "mtime"]), query("sortDir").optional().isIn(["asc", "desc"]), query("foldersFirst").optional().isBoolean()], handleValidationErrors, async (req, res) => {
  try {
    const rel = req.query.path || "."
    const targetUserId = req.query.userId
    if (targetUserId && Number(req.user.role) !== 1) {
      return res.status(403).json({ message: "Admin privileges required" })
    }
    const abs = resolveSafeFor(req, rel, targetUserId)
    const entries = await fsp.readdir(abs, { withFileTypes: true })
    const detailed = await Promise.all(
      entries.map(async (ent) => {
        const full = path.join(abs, ent.name)
        const st = await fsp.stat(full)
        return {
          name: ent.name,
          isDir: ent.isDirectory(),
          size: st.size,
          mtime: st.mtimeMs,
        }
      })
    )
    const total = detailed.length
    const sortBy = (req.query.sortBy || "name").toString()
    const sortDir = (req.query.sortDir || "asc").toString()
    const foldersFirst = req.query.foldersFirst === true || req.query.foldersFirst === "true" || req.query.foldersFirst === "1"
    const limit = req.query.limit ? Number(req.query.limit) : 100
    const offset = req.query.offset ? Number(req.query.offset) : 0

    // Sort
    detailed.sort((a, b) => {
      if (foldersFirst && a.isDir !== b.isDir) return a.isDir ? -1 : 1
      let cmp = 0
      if (sortBy === "name") cmp = a.name.localeCompare(b.name)
      else if (sortBy === "size") cmp = (a.size || 0) - (b.size || 0)
      else if (sortBy === "mtime") cmp = (a.mtime || 0) - (b.mtime || 0)
      return sortDir === "desc" ? -cmp : cmp
    })

    const paged = detailed.slice(offset, offset + limit)
    res.json({ path: rel, items: paged, total })
  } catch (err) {
    const code = err.status || 500
    res.status(code).json({ message: err.message || "Failed to list files" })
  }
})

// Create directory
app.post("/api/files/mkdir", requireAuth, fileWriteLimiter, [body("path").isString().isLength({ min: 1 }), body("userId").optional().isInt({ min: 1 })], handleValidationErrors, async (req, res) => {
  try {
    const { path: rel, userId: targetUserId } = req.body || {}
    if (!rel) return res.status(400).json({ message: "Path required" })
    if (targetUserId && Number(req.user.role) !== 1) {
      return res.status(403).json({ message: "Admin privileges required" })
    }
    const abs = resolveSafeFor(req, rel, targetUserId)
    await fsp.mkdir(abs, { recursive: true })
    await logFileAction(req.user.userId, "mkdir", rel)
    res.json({ message: "Directory created" })
  } catch (err) {
    res.status(400).json({ message: err.message || "Failed to create directory" })
  }
})

// Rename (user can rename within their own root)
app.post("/api/files/rename", requireAuth, fileWriteLimiter, [body("from").isString().isLength({ min: 1 }), body("to").isString().isLength({ min: 1 }), body("userId").optional().isInt({ min: 1 })], handleValidationErrors, async (req, res) => {
  try {
    const { from, to, userId: targetUserId } = req.body || {}
    if (!from || !to) return res.status(400).json({ message: "from and to required" })
    if (targetUserId && Number(req.user.role) !== 1) {
      return res.status(403).json({ message: "Admin privileges required" })
    }
    const absFrom = resolveSafeFor(req, from, targetUserId)
    const absTo = resolveSafeFor(req, to, targetUserId)
    await fsp.rename(absFrom, absTo)
    await logFileAction(req.user.userId, "rename", from, { to })
    res.json({ message: "Renamed" })
  } catch (err) {
    res.status(400).json({ message: err.message || "Failed to rename" })
  }
})

// Delete (user can delete within their own root)
app.delete("/api/files", requireAuth, fileWriteLimiter, [query("path").isString().isLength({ min: 1 }), query("userId").optional().isInt({ min: 1 })], handleValidationErrors, async (req, res) => {
  try {
    const rel = req.query.path
    const targetUserId = req.query.userId
    if (!rel) return res.status(400).json({ message: "Path required" })
    if (targetUserId && Number(req.user.role) !== 1) {
      return res.status(403).json({ message: "Admin privileges required" })
    }
    const abs = resolveSafeFor(req, rel, targetUserId)
    const st = await fsp.stat(abs).catch(() => null)
    if (!st) return res.status(404).json({ message: "Not found" })
    if (st.isDirectory()) {
      await fsp.rm(abs, { recursive: true, force: true })
    } else {
      await fsp.unlink(abs)
    }
    await logFileAction(req.user.userId, "delete", rel)
    res.json({ message: "Deleted" })
  } catch (err) {
    res.status(400).json({ message: err.message || "Failed to delete" })
  }
})

// Bulk delete
app.post("/api/files/bulk-delete", requireAuth, fileWriteLimiter, [body("paths").isArray({ min: 1 }), body("paths.*").isString().isLength({ min: 1 }), body("userId").optional().isInt({ min: 1 })], handleValidationErrors, async (req, res) => {
  try {
    const { paths = [], userId: targetUserId } = req.body || {}
    if (targetUserId && Number(req.user.role) !== 1) return res.status(403).json({ message: "Admin privileges required" })
    const results = []
    for (const rel of paths) {
      try {
        const abs = resolveSafeFor(req, rel, targetUserId)
        const st = await fsp.stat(abs).catch(() => null)
        if (!st) throw new Error("Not found")
        if (st.isDirectory()) await fsp.rm(abs, { recursive: true, force: true })
        else await fsp.unlink(abs)
        await logFileAction(req.user.userId, "delete", rel)
        results.push({ path: rel, ok: true })
      } catch (e) {
        results.push({ path: rel, ok: false, error: e.message || "Failed" })
      }
    }
    res.json({ message: `Deleted ${results.filter((r) => r.ok).length}/${results.length} items`, results })
  } catch (err) {
    res.status(400).json({ message: err.message || "Bulk delete failed" })
  }
})

// Upload
const upload = multer({ dest: path.join(FILE_ROOT, ".tmp") })
app.post("/api/files/upload", requireAuth, fileWriteLimiter, [query("path").optional().isString(), query("userId").optional().isInt({ min: 1 })], handleValidationErrors, upload.array("files"), async (req, res) => {
  try {
    const rel = req.query.path || "."
    const targetUserId = req.query.userId
    if (targetUserId && Number(req.user.role) !== 1) {
      return res.status(403).json({ message: "Admin privileges required" })
    }
    const absDest = resolveSafeFor(req, rel, targetUserId)
    await fsp.mkdir(absDest, { recursive: true })
    const moves = (req.files || []).map((file) => {
      const dest = path.join(absDest, file.originalname)
      return fsp.rename(file.path, dest).catch(async (e) => {
        if (e && e.code === "EXDEV") {
          // Cross-device link fallback: copy then unlink
          await fsp.copyFile(file.path, dest)
          await fsp.unlink(file.path)
        } else if (e && e.code === "EEXIST") {
          // If exists, append timestamp
          const parsed = path.parse(dest)
          const alt = path.join(parsed.dir, `${parsed.name}-${Date.now()}${parsed.ext}`)
          await fsp.rename(file.path, alt)
        } else {
          throw e
        }
      })
    })
    await Promise.all(moves)
    for (const f of req.files || []) {
      const p = path.join(rel === "." ? "" : rel, f.originalname).replace(/^\/+/, "")
      await logFileAction(req.user.userId, "upload", p)
    }
    res.json({ message: "Uploaded" })
  } catch (err) {
    res.status(400).json({ message: err.message || "Upload failed" })
  }
})

// Download file
app.get("/api/files/download", downloadLimiter, [query("path").isString().isLength({ min: 1 }), query("userId").optional().isInt({ min: 1 }), query("token").optional().isString()], handleValidationErrors, async (req, res) => {
  try {
    // Accept token from Authorization header or query token
    const auth = req.headers.authorization || ""
    const headerToken = auth.startsWith("Bearer ") ? auth.slice(7) : null
    const queryToken = req.query.token
    const token = headerToken || queryToken
    if (!token) return res.status(401).json({ message: "Unauthorized" })
    try {
      req.user = jwt.verify(token, process.env.JWT_SECRET)
    } catch (e) {
      return res.status(401).json({ message: "Invalid token" })
    }

    const rel = req.query.path
    const targetUserId = req.query.userId
    if (!rel) return res.status(400).json({ message: "Path required" })
    if (targetUserId && Number(req.user.role) !== 1) {
      return res.status(403).json({ message: "Admin privileges required" })
    }
    const abs = resolveSafeFor(req, rel, targetUserId)
    const st = await fsp.stat(abs)
    if (st.isDirectory()) return res.status(400).json({ message: "Use zip endpoint for directories" })
    await logFileAction(req.user.userId, "download", rel)
    res.download(abs)
  } catch (err) {
    res.status(400).json({ message: err.message || "Download failed" })
  }
})

// Zip and stream directory or file
app.get("/api/files/zip", downloadLimiter, [query("path").isString().isLength({ min: 1 }), query("userId").optional().isInt({ min: 1 }), query("token").optional().isString()], handleValidationErrors, async (req, res) => {
  try {
    const auth = req.headers.authorization || ""
    const headerToken = auth.startsWith("Bearer ") ? auth.slice(7) : null
    const queryToken = req.query.token
    const token = headerToken || queryToken
    if (!token) return res.status(401).json({ message: "Unauthorized" })
    try {
      req.user = jwt.verify(token, process.env.JWT_SECRET)
    } catch (e) {
      return res.status(401).json({ message: "Invalid token" })
    }

    const rel = req.query.path
    const targetUserId = req.query.userId
    if (!rel) return res.status(400).json({ message: "Path required" })
    if (targetUserId && Number(req.user.role) !== 1) {
      return res.status(403).json({ message: "Admin privileges required" })
    }
    const abs = resolveSafeFor(req, rel, targetUserId)
    const st = await fsp.stat(abs)

    const baseName = st.isDirectory() ? path.basename(abs) : path.parse(abs).name
    res.setHeader("Content-Type", "application/zip")
    res.setHeader("Content-Disposition", `attachment; filename="${baseName}.zip"`)
    const archive = archiver("zip", { zlib: { level: 9 } })
    archive.on("error", (err) => {
      res.status(500).end(`Zip error: ${err.message}`)
    })
    archive.pipe(res)

    if (st.isDirectory()) {
      archive.directory(abs, baseName)
    } else {
      archive.file(abs, { name: path.basename(abs) })
    }
    archive.finalize()
    await logFileAction(req.user.userId, "zip", rel)
  } catch (err) {
    res.status(400).json({ message: err.message || "Zip failed" })
  }
})

// Zip multiple paths
app.post("/api/files/zip-multi", downloadLimiter, [body("paths").isArray({ min: 1 }), body("paths.*").isString().isLength({ min: 1 }), body("userId").optional().isInt({ min: 1 }), query("token").optional().isString()], handleValidationErrors, async (req, res) => {
  try {
    const auth = req.headers.authorization || ""
    const headerToken = auth.startsWith("Bearer ") ? auth.slice(7) : null
    const queryToken = req.query.token
    const token = headerToken || queryToken
    if (!token) return res.status(401).json({ message: "Unauthorized" })
    try {
      req.user = jwt.verify(token, process.env.JWT_SECRET)
    } catch (e) {
      return res.status(401).json({ message: "Invalid token" })
    }
    const { paths = [], userId: targetUserId } = req.body || {}
    if (targetUserId && Number(req.user.role) !== 1) return res.status(403).json({ message: "Admin privileges required" })
    res.setHeader("Content-Type", "application/zip")
    const stamp = new Date().toISOString().replace(/[:.]/g, "-")
    res.setHeader("Content-Disposition", `attachment; filename=selection-${stamp}.zip`)
    const archive = archiver("zip", { zlib: { level: 9 } })
    archive.on("error", (err) => {
      res.status(500).end(`Zip error: ${err.message}`)
    })
    archive.pipe(res)
    for (const rel of paths) {
      try {
        const abs = resolveSafeFor(req, rel, targetUserId)
        const st = await fsp.stat(abs)
        if (st.isDirectory()) archive.directory(abs, path.basename(abs))
        else archive.file(abs, { name: path.basename(abs) })
      } catch {}
    }
    archive.finalize()
    await logFileAction(req.user.userId, "zip-multi", ".", { paths })
  } catch (err) {
    res.status(400).json({ message: err.message || "Zip failed" })
  }
})

// Zip and save to a destination path in user's storage
app.post(
  "/api/files/zip-save",
  requireAuth,
  fileWriteLimiter,
  [
    body("destPath").isString().isLength({ min: 1 }),
    body("path").optional().isString().isLength({ min: 1 }),
    body("paths").optional().isArray({ min: 1 }),
    body("paths.*").optional().isString().isLength({ min: 1 }),
    body("userId").optional().isInt({ min: 1 }),
  ],
  handleValidationErrors,
  async (req, res) => {
    try {
      const { destPath, path: singlePath, paths: multiPaths = [], userId: targetUserId } = req.body || {}
      if (!destPath) return res.status(400).json({ message: "destPath required" })
      if (targetUserId && Number(req.user.role) !== 1) return res.status(403).json({ message: "Admin privileges required" })
      const list = Array.isArray(multiPaths) && multiPaths.length ? multiPaths : singlePath ? [singlePath] : []
      if (!list.length) return res.status(400).json({ message: "Provide path or paths" })

      // Resolve destination and ensure .zip extension
      const destAbs = resolveSafeFor(req, destPath, targetUserId)
  const destDir = path.dirname(destAbs)
      await fsp.mkdir(destDir, { recursive: true })
  const normalizedDest = destAbs.endsWith(".zip") ? destAbs : destAbs + ".zip"

      // Create writable stream and zip
      const out = fs.createWriteStream(normalizedDest)
      const archive = archiver("zip", { zlib: { level: 9 } })
      archive.on("error", (err) => {
        throw err
      })
      archive.pipe(out)
      for (const rel of list) {
        const abs = resolveSafeFor(req, rel, targetUserId)
        const st = await fsp.stat(abs)
        if (st.isDirectory()) archive.directory(abs, path.basename(abs))
        else archive.file(abs, { name: path.basename(abs) })
      }
      archive.finalize()

      await new Promise((resolve, reject) => {
        out.on("close", resolve)
        out.on("error", reject)
      })

      await logFileAction(req.user.userId, "zip-save", destPath, { count: list.length })
  res.json({ message: "Zip saved", destPath: path.basename(normalizedDest) })
    } catch (err) {
      res.status(400).json({ message: err.message || "Zip save failed" })
    }
  }
)

// Content preview endpoints
const mime = require("mime-types")

// Raw stream with proper Content-Type (no download disposition)
app.get("/api/files/raw", downloadLimiter, [query("path").isString().isLength({ min: 1 }), query("userId").optional().isInt({ min: 1 }), query("token").optional().isString()], handleValidationErrors, async (req, res) => {
  try {
    const auth = req.headers.authorization || ""
    const headerToken = auth.startsWith("Bearer ") ? auth.slice(7) : null
    const queryToken = req.query.token
    const token = headerToken || queryToken
    if (!token) return res.status(401).json({ message: "Unauthorized" })
    try {
      req.user = jwt.verify(token, process.env.JWT_SECRET)
    } catch (e) {
      return res.status(401).json({ message: "Invalid token" })
    }
    const rel = req.query.path
    const targetUserId = req.query.userId
    if (!rel) return res.status(400).json({ message: "Path required" })
    if (targetUserId && Number(req.user.role) !== 1) {
      return res.status(403).json({ message: "Admin privileges required" })
    }
    const abs = resolveSafeFor(req, rel, targetUserId)
    const st = await fsp.stat(abs)
    if (st.isDirectory()) return res.status(400).json({ message: "Not a file" })
    const type = mime.lookup(abs) || "application/octet-stream"
    res.setHeader("Content-Type", type)
    await logFileAction(req.user.userId, "preview", rel)
    fs.createReadStream(abs).pipe(res)
  } catch (err) {
    res.status(400).json({ message: err.message || "Raw stream failed" })
  }
})

// Read small text files for preview (limit 1MB)
app.get("/api/files/text", requireAuth, [query("path").isString().isLength({ min: 1 }), query("userId").optional().isInt({ min: 1 })], handleValidationErrors, async (req, res) => {
  try {
    const rel = req.query.path
    const targetUserId = req.query.userId
    if (!rel) return res.status(400).json({ message: "Path required" })
    if (targetUserId && Number(req.user.role) !== 1) {
      return res.status(403).json({ message: "Admin privileges required" })
    }
    const abs = resolveSafeFor(req, rel, targetUserId)
    const st = await fsp.stat(abs)
    if (st.size > 1024 * 1024) return res.status(413).json({ message: "File too large for text preview" })
    const buf = await fsp.readFile(abs)
    await logFileAction(req.user.userId, "preview-text", rel)
    res.json({ content: buf.toString("utf8") })
  } catch (err) {
    res.status(400).json({ message: err.message || "Text preview failed" })
  }
})

// Write text file with optional backup
app.post("/api/files/write", requireAuth, fileWriteLimiter, [body("path").isString().isLength({ min: 1 }), body("content").isString(), body("backup").optional().isBoolean(), body("userId").optional().isInt({ min: 1 })], handleValidationErrors, async (req, res) => {
  try {
    const { path: rel, content, backup, userId: targetUserId } = req.body || {}
    if (!rel || typeof content !== "string") return res.status(400).json({ message: "path and content required" })
    if (targetUserId && Number(req.user.role) !== 1) {
      return res.status(403).json({ message: "Admin privileges required" })
    }
    const abs = resolveSafeFor(req, rel, targetUserId)
    await fsp.mkdir(path.dirname(abs), { recursive: true })
    // Backup if requested and file exists
    const exists = await fsp
      .stat(abs)
      .then(() => true)
      .catch(() => false)
    if (backup && exists) {
      const parsed = path.parse(abs)
      const stamp = new Date().toISOString().replace(/[:.]/g, "-")
      const bak = path.join(parsed.dir, `${parsed.name}.${stamp}.bak${parsed.ext}`)
      await fsp.copyFile(abs, bak)
    }
    await fsp.writeFile(abs, content, "utf8")
    await logFileAction(req.user.userId, "write", rel, { backup: !!backup, targetUserId: targetUserId || req.user.userId })
    res.json({ message: "Saved" })
  } catch (err) {
    res.status(400).json({ message: err.message || "Save failed" })
  }
})

// ---- Audit logging ----
async function ensureFileAuditTable() {
  await pool.query(`
    CREATE TABLE IF NOT EXISTS file_audit (
      id SERIAL PRIMARY KEY,
      user_id INTEGER NOT NULL,
      action VARCHAR(32) NOT NULL,
      rel_path TEXT NOT NULL,
      details JSONB,
      ts TIMESTAMP DEFAULT CURRENT_TIMESTAMP
    )
  `)
}

async function logFileAction(userId, action, relPath, details = null) {
  try {
    await pool.query("INSERT INTO file_audit (user_id, action, rel_path, details) VALUES ($1, $2, $3, $4)", [userId, action, relPath, details])
  } catch (e) {
    console.error("audit log failed:", e.message)
  }
}

// ---- Simple math captcha ----
function generateCaptcha() {
  const a = Math.floor(Math.random() * 9) + 1
  const b = Math.floor(Math.random() * 9) + 1
  return { a, b, op: "+" }
}

function signCaptcha(payload) {
  return jwt.sign(payload, process.env.JWT_SECRET, { expiresIn: "5m" })
}

function verifyCaptcha(token, answer) {
  try {
    const data = jwt.verify(token, process.env.JWT_SECRET)
    const expected = data.op === "+" ? data.a + data.b : null
    return Number(answer) === expected
  } catch {
    return false
  }
}

app.get("/api/auth/captcha", (req, res) => {
  const { a, b, op } = generateCaptcha()
  const token = signCaptcha({ a, b, op })
  res.json({ token, prompt: `What is ${a} ${op} ${b}?` })
})

// Registration
app.post("/api/auth/register", authLimiter, [body("username").isString().isLength({ min: 3 }).trim(), body("email").isEmail().normalizeEmail(), body("password").isString().isLength({ min: 6 }), body("captchaToken").exists(), body("captchaAnswer").exists()], handleValidationErrors, async (req, res) => {
  const { username, email, password, captchaToken, captchaAnswer } = req.body
  if (!username || !email || !password) {
    return res.status(400).json({ message: "All fields are required" })
  }
  if (!captchaToken || typeof captchaAnswer === "undefined") {
    return res.status(400).json({ message: "Captcha required" })
  }
  if (!verifyCaptcha(captchaToken, captchaAnswer)) {
    return res.status(400).json({ message: "Invalid captcha" })
  }
  try {
    // Check for existing user
    const exists = await pool.query("SELECT id FROM users WHERE email = $1 OR username = $2", [email, username])
    if (exists.rows.length > 0) {
      return res.status(409).json({ message: "User already exists" })
    }
    // Hash password
    const hash = await bcrypt.hash(password, 10)
    // Create user (inactive)
    const result = await pool.query("INSERT INTO users (username, email, password_hash, role_id, is_active) VALUES ($1, $2, $3, 2, false) RETURNING id, email", [username, email, hash])
    // Generate activation token
    const activationToken = jwt.sign({ userId: result.rows[0].id }, process.env.JWT_SECRET, { expiresIn: "1d" })
    // Send activation email
    await sendEmail(email, "Activate your account", `Activation link: ${process.env.FRONTEND_URL}/activate?token=${activationToken}`)
    res.json({ message: "Registration successful. Check your email to activate your account." })
  } catch (err) {
    console.error(err)
    res.status(500).json({ message: "Server error" })
  }
})

// Login
app.post("/api/auth/login", authLimiter, [body("email").isEmail().normalizeEmail(), body("password").isString().isLength({ min: 1 }), body("captchaToken").exists(), body("captchaAnswer").exists()], handleValidationErrors, async (req, res) => {
  const { email, password, captchaToken, captchaAnswer } = req.body
  if (!email || !password) {
    return res.status(400).json({ message: "Email and password are required" })
  }
  if (!captchaToken || typeof captchaAnswer === "undefined") {
    return res.status(400).json({ message: "Captcha required" })
  }
  if (!verifyCaptcha(captchaToken, captchaAnswer)) {
    return res.status(400).json({ message: "Invalid captcha" })
  }
  try {
    // Find user by email
    const userResult = await pool.query("SELECT * FROM users WHERE email = $1", [email])
    if (userResult.rows.length === 0) {
      return res.status(401).json({ message: "Invalid credentials" })
    }
    const user = userResult.rows[0]
    // Check password
    const valid = await bcrypt.compare(password, user.password_hash)
    if (!valid) {
      return res.status(401).json({ message: "Invalid credentials" })
    }
    if (!user.is_active) {
      return res.status(403).json({ message: "Account not activated" })
    }
    // Issue JWT
    const token = jwt.sign({ userId: user.id, role: user.role_id }, process.env.JWT_SECRET, { expiresIn: "2h" })
    // Optionally store session in Redis
    await redis.set(`session:${user.id}`, token, "EX", 7200)
    res.json({ token })
  } catch (err) {
    console.error(err)
    res.status(500).json({ message: "Server error" })
  }
})

// Logout
app.post("/api/auth/logout", async (req, res) => {
  const token = req.headers.authorization?.split(" ")[1]
  if (!token) return res.status(400).json({ message: "No token provided" })
  try {
    const payload = jwt.verify(token, process.env.JWT_SECRET)
    await redis.del(`session:${payload.userId}`)
    res.json({ message: "Logged out" })
  } catch (err) {
    res.status(400).json({ message: "Invalid token" })
  }
})

// Password reset request
app.post("/api/auth/forgot-password", authLimiter, [body("email").isEmail().normalizeEmail(), body("captchaToken").exists(), body("captchaAnswer").exists()], handleValidationErrors, async (req, res) => {
  const { email, captchaToken, captchaAnswer } = req.body
  if (!email) return res.status(400).json({ message: "Email required" })
  if (!captchaToken || typeof captchaAnswer === "undefined") {
    return res.status(400).json({ message: "Captcha required" })
  }
  if (!verifyCaptcha(captchaToken, captchaAnswer)) {
    return res.status(400).json({ message: "Invalid captcha" })
  }
  try {
    const userResult = await pool.query("SELECT id FROM users WHERE email = $1", [email])
    if (userResult.rows.length === 0) return res.status(404).json({ message: "User not found" })
    const userId = userResult.rows[0].id
    const resetToken = jwt.sign({ userId }, process.env.JWT_SECRET, { expiresIn: "1h" })
    await sendEmail(email, "Password Reset", `Reset link: ${process.env.FRONTEND_URL}/reset-password?token=${resetToken}`)
    res.json({ message: "Password reset email sent" })
  } catch (err) {
    console.error(err)
    res.status(500).json({ message: "Server error" })
  }
})

// Password reset
app.post("/api/auth/reset-password", authLimiter, [body("token").isString().isLength({ min: 10 }), body("newPassword").isString().isLength({ min: 6 }), body("captchaToken").exists(), body("captchaAnswer").exists()], handleValidationErrors, async (req, res) => {
  const { token, newPassword, captchaToken, captchaAnswer } = req.body
  if (!token || !newPassword) return res.status(400).json({ message: "Token and new password required" })
  if (!captchaToken || typeof captchaAnswer === "undefined") {
    return res.status(400).json({ message: "Captcha required" })
  }
  if (!verifyCaptcha(captchaToken, captchaAnswer)) {
    return res.status(400).json({ message: "Invalid captcha" })
  }
  try {
    const payload = jwt.verify(token, process.env.JWT_SECRET)
    const hash = await bcrypt.hash(newPassword, 10)
    await pool.query("UPDATE users SET password_hash = $1 WHERE id = $2", [hash, payload.userId])
    res.json({ message: "Password reset successful" })
  } catch (err) {
    res.status(400).json({ message: "Invalid or expired token" })
  }
})

// Account activation
app.post("/api/auth/activate", [body("token").isString().isLength({ min: 10 })], handleValidationErrors, async (req, res) => {
  const { token } = req.body
  if (!token) return res.status(400).json({ message: "Token required" })
  try {
    const payload = jwt.verify(token, process.env.JWT_SECRET)
    await pool.query("UPDATE users SET is_active = true WHERE id = $1", [payload.userId])
    res.json({ message: "Account activated" })
  } catch (err) {
    res.status(400).json({ message: "Invalid or expired token" })
  }
})

// Resend activation email
app.post("/api/auth/resend-activation", authLimiter, [body("email").isEmail().normalizeEmail()], handleValidationErrors, async (req, res) => {
  const { email } = req.body
  if (!email) return res.status(400).json({ message: "Email required" })
  try {
    // Find user by email
    const userResult = await pool.query("SELECT id, email, is_active FROM users WHERE email = $1", [email])
    if (userResult.rows.length === 0) {
      return res.status(404).json({ message: "User not found" })
    }
    const user = userResult.rows[0]

    // Check if already activated
    if (user.is_active) {
      return res.status(400).json({ message: "Account is already activated" })
    }

    // Generate new activation token
    const activationToken = jwt.sign({ userId: user.id }, process.env.JWT_SECRET, { expiresIn: "1d" })

    // Send activation email
    await sendEmail(email, "Activate your account", `Activation link: ${process.env.FRONTEND_URL}/activate?token=${activationToken}`)

    res.json({ message: "Activation email resent. Check your email." })
  } catch (err) {
    console.error(err)
    res.status(500).json({ message: "Server error" })
  }
})

// Get user profile
app.get("/api/auth/profile", async (req, res) => {
  const token = req.headers.authorization?.split(" ")[1]
  if (!token) return res.status(401).json({ message: "No token provided" })
  try {
    const payload = jwt.verify(token, process.env.JWT_SECRET)
    const userResult = await pool.query("SELECT id, username, email, role_id, is_active, created_at FROM users WHERE id = $1", [payload.userId])
    if (userResult.rows.length === 0) return res.status(404).json({ message: "User not found" })
    res.json(userResult.rows[0])
  } catch (err) {
    res.status(401).json({ message: "Invalid token" })
  }
})

// Admin: list all users (basic profile view)
app.get("/api/admin/users", requireAuth, requireAdmin, async (req, res) => {
  try {
    const r = await pool.query("SELECT id, username, email, role_id, is_active, created_at FROM users ORDER BY id ASC")
    res.json({ users: r.rows })
  } catch (e) {
    res.status(500).json({ message: e.message || "Failed to update active state" })
  }
})

// Admin: system health check (DB, Redis, SMTP)
app.get("/api/admin/health", requireAuth, requireAdmin, async (req, res) => {
  const result = { db: { ok: false, error: null }, redis: { ok: false, error: null }, smtp: { ok: false, error: null } }
  // DB
  try {
    await pool.query("SELECT 1")
    result.db.ok = true
  } catch (e) {
    result.db.error = e.message
  }
  // Redis
  try {
    const pong = await redis.ping()
    result.redis.ok = pong === "PONG"
    if (!result.redis.ok) result.redis.error = `Unexpected PING response: ${pong}`
  } catch (e) {
    result.redis.error = e.message
  }
  // SMTP (verify)
  try {
    const transportConfig = { host: process.env.EMAIL_HOST, port: parseInt(process.env.EMAIL_PORT), secure: false }
    if (process.env.EMAIL_USER && process.env.EMAIL_USER !== "null" && process.env.EMAIL_PASS && process.env.EMAIL_PASS !== "null") {
      transportConfig.auth = { user: process.env.EMAIL_USER, pass: process.env.EMAIL_PASS }
    }
    const transporter = nodemailer.createTransport(transportConfig)
    await Promise.race([transporter.verify(), new Promise((_, rej) => setTimeout(() => rej(new Error("SMTP verify timeout")), 3000))])
    result.smtp.ok = true
  } catch (e) {
    result.smtp.error = e.message
  }
  res.json(result)
})

// Admin: serve development progress markdown document
app.get("/api/admin/docs/progress", requireAuth, requireAdmin, async (req, res) => {
  try {
    const docPath = path.join(process.cwd(), "docs", "DEVELOPMENT_PROGRESS.md")
    const exists = fs.existsSync(docPath)
    if (!exists) return res.status(404).json({ message: "Progress document not found" })
    const content = await fsp.readFile(docPath, "utf8")
    res.setHeader("Content-Type", "text/markdown; charset=utf-8")
    res.send(content)
  } catch (e) {
    res.status(500).json({ message: e.message || "Failed to load document" })
  }
})

// Admin: activate/deactivate a user
app.post("/api/admin/users/:id/activate", requireAuth, requireAdmin, [param("id").isInt({ min: 1 }), body("active").isBoolean()], handleValidationErrors, async (req, res) => {
  const id = Number(req.params.id)
  const { active } = req.body || {}
  if (!id || typeof active === "undefined") return res.status(400).json({ message: "id and active required" })
  try {
    await pool.query("UPDATE users SET is_active=$1 WHERE id=$2", [!!active, id])
    res.json({ message: "Updated" })
  } catch (e) {
    res.status(500).json({ message: e.message || "Failed to update role" })
  }
})

// Admin: change role
app.post("/api/admin/users/:id/role", requireAuth, requireAdmin, [param("id").isInt({ min: 1 }), body("roleId").isInt({ min: 1, max: 2 })], handleValidationErrors, async (req, res) => {
  const id = Number(req.params.id)
  const { roleId } = req.body || {}
  if (!id || !roleId) return res.status(400).json({ message: "id and roleId required" })
  try {
    await pool.query("UPDATE users SET role_id=$1 WHERE id=$2", [Number(roleId), id])
    res.json({ message: "Updated" })
  } catch (e) {
    res.status(500).json({ message: e.message || "Failed to resend activation" })
  }
})

// Admin: resend activation to a specific user
app.post("/api/admin/users/:id/resend-activation", requireAuth, requireAdmin, [param("id").isInt({ min: 1 })], handleValidationErrors, async (req, res) => {
  const id = Number(req.params.id)
  if (!id) return res.status(400).json({ message: "id required" })
  try {
    const r = await pool.query("SELECT email, is_active FROM users WHERE id=$1", [id])
    if (r.rows.length === 0) return res.status(404).json({ message: "User not found" })
    const user = r.rows[0]
    if (user.is_active) return res.status(400).json({ message: "Account already active" })
    const activationToken = jwt.sign({ userId: id }, process.env.JWT_SECRET, { expiresIn: "1d" })
    await sendEmail(user.email, "Activate your account", `Activation link: ${process.env.FRONTEND_URL}/activate?token=${activationToken}`)
    res.json({ message: "Activation email sent" })
  } catch (e) {
    res.status(500).json({ message: e.message || "Failed to send reset" })
  }
})

// Admin: send password reset link to a specific user
app.post("/api/admin/users/:id/send-reset", requireAuth, requireAdmin, [param("id").isInt({ min: 1 })], handleValidationErrors, async (req, res) => {
  const id = Number(req.params.id)
  if (!id) return res.status(400).json({ message: "id required" })
  try {
    const r = await pool.query("SELECT email FROM users WHERE id=$1", [id])
    if (r.rows.length === 0) return res.status(404).json({ message: "User not found" })
    const resetToken = jwt.sign({ userId: id }, process.env.JWT_SECRET, { expiresIn: "1h" })
    await sendEmail(r.rows[0].email, "Password Reset", `Reset link: ${process.env.FRONTEND_URL}/reset-password?token=${resetToken}`)
    res.json({ message: "Reset email sent" })
  } catch (e) {
    res.status(500).json({ message: "Server error" })
  }
})

// Admin: send a test email to verify SMTP
app.post("/api/admin/test-email", requireAuth, requireAdmin, [body("to").optional().isEmail().normalizeEmail(), body("subject").optional().isString().isLength({ min: 1, max: 200 }), body("text").optional().isString().isLength({ min: 1, max: 2000 })], handleValidationErrors, async (req, res) => {
  try {
    let { to, subject, text } = req.body || {}
    if (!to) {
      const r = await pool.query("SELECT email FROM users WHERE id=$1", [req.user.userId])
      to = r.rows[0]?.email
    }
    subject = subject || "SMTP Test"
    text = text || `This is a test email from Control Panel. Time: ${new Date().toISOString()}`
    if (!to) return res.status(400).json({ message: "No recipient email available" })
    await sendEmail(to, subject, text)
    res.json({ message: `Test email sent to ${to}` })
  } catch (e) {
    res.status(500).json({ message: e.message || "Failed to send test email" })
  }
})

// Admin: file audit listing
app.get("/api/admin/file-audit", requireAuth, requireAdmin, [query("userId").optional().isInt({ min: 1 }), query("action").optional().isString(), query("from").optional().isISO8601(), query("to").optional().isISO8601(), query("limit").optional().isInt({ min: 1, max: 500 }), query("offset").optional().isInt({ min: 0 })], handleValidationErrors, async (req, res) => {
  const { userId, action, from, to, limit = 100, offset = 0 } = req.query
  try {
    const clauses = []
    const params = []
    let idx = 1
    if (userId) {
      clauses.push(`user_id = $${idx++}`)
      params.push(Number(userId))
    }
    if (action) {
      clauses.push(`action = $${idx++}`)
      params.push(String(action))
    }
    if (from) {
      clauses.push(`ts >= $${idx++}`)
      params.push(new Date(String(from)))
    }
    if (to) {
      clauses.push(`ts <= $${idx++}`)
      params.push(new Date(String(to)))
    }
    const where = clauses.length ? `WHERE ${clauses.join(" AND ")}` : ""
    const q = `SELECT * FROM file_audit ${where} ORDER BY ts DESC LIMIT $${idx++} OFFSET $${idx++}`
    params.push(Number(limit))
    params.push(Number(offset))
    const rows = await pool.query(q, params)
    const countQ = `SELECT count(*)::int as cnt FROM file_audit ${where}`
    const count = await pool.query(countQ, params.slice(0, params.length - 2))
    res.json({ items: rows.rows, total: count.rows[0].cnt })
  } catch (e) {
    res.status(500).json({ message: "Server error" })
  }
})

// Check availability
app.get("/api/auth/check", async (req, res) => {
  const { email, username } = req.query
  try {
    let emailExists = false,
      usernameExists = false
    if (email) {
      const r = await pool.query("SELECT 1 FROM users WHERE email=$1", [email])
      emailExists = r.rows.length > 0
    }
    if (username) {
      const r = await pool.query("SELECT 1 FROM users WHERE username=$1", [username])
      usernameExists = r.rows.length > 0
    }
    res.json({ emailExists, usernameExists })
  } catch (e) {
    res.status(500).json({ message: "Server error" })
  }
})

// Change password
app.post("/api/auth/change-password", requireAuth, async (req, res) => {
  const { currentPassword, newPassword } = req.body || {}
  if (!currentPassword || !newPassword) return res.status(400).json({ message: "currentPassword and newPassword required" })
  try {
    const userResult = await pool.query("SELECT id, password_hash FROM users WHERE id = $1", [req.user.userId])
    if (userResult.rows.length === 0) return res.status(404).json({ message: "User not found" })
    const user = userResult.rows[0]
    const ok = await bcrypt.compare(currentPassword, user.password_hash)
    if (!ok) return res.status(401).json({ message: "Current password is incorrect" })
    const hash = await bcrypt.hash(newPassword, 10)
    await pool.query("UPDATE users SET password_hash=$1 WHERE id=$2", [hash, req.user.userId])
    res.json({ message: "Password changed" })
  } catch (e) {
    res.status(500).json({ message: "Server error" })
  }
})

// Basic dashboard info
app.get("/api/dashboard", async (req, res) => {
  // ...return system info, user info...
  res.json({ message: "Dashboard endpoint" })
})

const PORT = process.env.PORT || 5000
app.listen(PORT, async () => {
  console.log(`Backend running on port ${PORT}`)
  // Create test accounts if not exist
  try {
    await ensureFileAuditTable()
    const adminExists = await pool.query("SELECT id FROM users WHERE email = $1", ["admin@demo.local"])
    if (adminExists.rows.length === 0) {
      const hash = await bcrypt.hash("adminpass", 10)
      await pool.query("INSERT INTO users (username, email, password_hash, role_id, is_active) VALUES ($1, $2, $3, 1, true)", ["admin", "admin@demo.local", hash])
      console.log("Test admin account created: admin@demo.local / adminpass")
    }
    const userExists = await pool.query("SELECT id FROM users WHERE email = $1", ["user@demo.local"])
    if (userExists.rows.length === 0) {
      const hash = await bcrypt.hash("userpass", 10)
      await pool.query("INSERT INTO users (username, email, password_hash, role_id, is_active) VALUES ($1, $2, $3, 2, true)", ["user", "user@demo.local", hash])
      console.log("Test user account created: user@demo.local / userpass")
    }
  } catch (err) {
    console.error("Error creating test accounts:", err)
  }
})

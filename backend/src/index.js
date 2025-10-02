// Entry point for Express server
require("dotenv").config()
const express = require("express")
const cors = require("cors")
const jwt = require("jsonwebtoken")
const bcrypt = require("bcryptjs")
const { Pool } = require("pg")
const Redis = require("ioredis")
const nodemailer = require("nodemailer")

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
  // Configure SMTP transport for mailpit (no auth required)
  const transportConfig = {
    host: process.env.EMAIL_HOST,
    port: parseInt(process.env.EMAIL_PORT),
    secure: false,
  }
  
  // Only add auth if credentials are provided and not null
  if (process.env.EMAIL_USER && process.env.EMAIL_USER !== 'null' && process.env.EMAIL_PASS && process.env.EMAIL_PASS !== 'null') {
    transportConfig.auth = {
      user: process.env.EMAIL_USER,
      pass: process.env.EMAIL_PASS,
    }
  }
  
  const transporter = nodemailer.createTransport(transportConfig)
  await transporter.sendMail({ 
    from: process.env.EMAIL_FROM, 
    to, 
    subject, 
    text 
  })
}

// Registration
app.post("/api/auth/register", async (req, res) => {
  const { username, email, password } = req.body
  if (!username || !email || !password) {
    return res.status(400).json({ message: "All fields are required" })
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
app.post("/api/auth/login", async (req, res) => {
  const { email, password } = req.body
  if (!email || !password) {
    return res.status(400).json({ message: "Email and password are required" })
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
app.post("/api/auth/forgot-password", async (req, res) => {
  const { email } = req.body
  if (!email) return res.status(400).json({ message: "Email required" })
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
app.post("/api/auth/reset-password", async (req, res) => {
  const { token, newPassword } = req.body
  if (!token || !newPassword) return res.status(400).json({ message: "Token and new password required" })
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
app.post("/api/auth/activate", async (req, res) => {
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
app.post("/api/auth/resend-activation", async (req, res) => {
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
    await sendEmail(
      email, 
      "Activate your account", 
      `Activation link: ${process.env.FRONTEND_URL}/activate?token=${activationToken}`
    )
    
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
    const userResult = await pool.query("SELECT id, username, email, role_id, is_active FROM users WHERE id = $1", [payload.userId])
    if (userResult.rows.length === 0) return res.status(404).json({ message: "User not found" })
    res.json(userResult.rows[0])
  } catch (err) {
    res.status(401).json({ message: "Invalid token" })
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

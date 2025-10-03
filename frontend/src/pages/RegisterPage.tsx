import React from "react"
import { TextField, Button, Typography, Box, Alert, InputAdornment, IconButton, Link, LinearProgress } from "@mui/material"
import Visibility from "@mui/icons-material/Visibility"
import VisibilityOff from "@mui/icons-material/VisibilityOff"
import AuthLayout from "../components/AuthLayout"
import { useState } from "react"
import { register, getCaptcha, checkAvailability } from "../api/auth"

const RegisterPage: React.FC = () => {
  const [username, setUsername] = useState("")
  const [email, setEmail] = useState("")
  const [password, setPassword] = useState("")
  const [error, setError] = useState("")
  const [loading, setLoading] = useState(false)
  const [success, setSuccess] = useState("")
  const [confirm, setConfirm] = useState("")
  const [showPassword, setShowPassword] = useState(false)
  const [showConfirm, setShowConfirm] = useState(false)
  const [captchaPrompt, setCaptchaPrompt] = useState("")
  const [captchaToken, setCaptchaToken] = useState("")
  const [captchaAnswer, setCaptchaAnswer] = useState("")
  const [emailTaken, setEmailTaken] = useState<boolean | null>(null)
  const [usernameTaken, setUsernameTaken] = useState<boolean | null>(null)
  const [strength, setStrength] = useState(0)

  const loadCaptcha = async () => {
    try {
      const { data } = await getCaptcha()
      setCaptchaPrompt(data.prompt)
      setCaptchaToken(data.token)
      setCaptchaAnswer("")
    } catch {
      setCaptchaPrompt("Captcha unavailable. Try again.")
    }
  }

  React.useEffect(() => {
    loadCaptcha()
  }, [])

  React.useEffect(() => {
    // rudimentary strength: length + character variety
    let s = 0
    if (password.length >= 8) s += 30
    if (/[A-Z]/.test(password)) s += 20
    if (/[a-z]/.test(password)) s += 20
    if (/[0-9]/.test(password)) s += 15
    if (/[^A-Za-z0-9]/.test(password)) s += 15
    setStrength(Math.min(s, 100))
  }, [password])

  // Debounced availability checks
  React.useEffect(() => {
    const t = setTimeout(async () => {
      try {
        if (email) {
          const r = await checkAvailability({ email })
          setEmailTaken(r.data.emailExists)
        } else setEmailTaken(null)
        if (username) {
          const r2 = await checkAvailability({ username })
          setUsernameTaken(r2.data.usernameExists)
        } else setUsernameTaken(null)
      } catch {
        // ignore
      }
    }, 400)
    return () => clearTimeout(t)
  }, [email, username])

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    setError("")
    setSuccess("")
    if (!username || !email || !password) {
      setError("All fields are required")
      return
    }
    if (password.length < 8) {
      setError("Password must be at least 8 characters")
      return
    }
    if (password !== confirm) {
      setError("Passwords do not match")
      return
    }
    setLoading(true)
    try {
      await register(username, email, password, captchaToken, captchaAnswer)
      setSuccess("Registration successful! Check your email to activate your account.")
      loadCaptcha()
    } catch (err: any) {
      setError(err.response?.data?.message || "Registration failed")
    } finally {
      setLoading(false)
    }
  }

  return (
    <AuthLayout title="Create your account">
      <form onSubmit={handleSubmit} noValidate>
        <TextField label="Username" required fullWidth margin="normal" value={username} onChange={(e) => setUsername(e.target.value)} />
        {usernameTaken !== null && (
          <Typography variant="caption" color={usernameTaken ? "error" : "success.main"}>
            {usernameTaken ? "Username is already taken" : "Username is available"}
          </Typography>
        )}
        <TextField label="Email" type="email" required fullWidth margin="normal" value={email} onChange={(e) => setEmail(e.target.value)} />
        {emailTaken !== null && (
          <Typography variant="caption" color={emailTaken ? "error" : "success.main"}>
            {emailTaken ? "Email is already registered" : "Email looks good"}
          </Typography>
        )}
        <TextField
          label="Password"
          type={showPassword ? "text" : "password"}
          required
          fullWidth
          margin="normal"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          helperText="Use at least 8 characters"
          InputProps={{
            endAdornment: (
              <InputAdornment position="end">
                <IconButton onClick={() => setShowPassword((s) => !s)} edge="end">
                  {showPassword ? <VisibilityOff /> : <Visibility />}
                </IconButton>
              </InputAdornment>
            ),
          }}
        />
        <Box sx={{ mt: 1 }}>
          <LinearProgress variant="determinate" value={strength} />
          <Typography variant="caption" color="text.secondary">
            Password strength: {strength}%
          </Typography>
        </Box>
        <TextField
          label="Confirm Password"
          type={showConfirm ? "text" : "password"}
          required
          fullWidth
          margin="normal"
          value={confirm}
          onChange={(e) => setConfirm(e.target.value)}
          InputProps={{
            endAdornment: (
              <InputAdornment position="end">
                <IconButton onClick={() => setShowConfirm((s) => !s)} edge="end">
                  {showConfirm ? <VisibilityOff /> : <Visibility />}
                </IconButton>
              </InputAdornment>
            ),
          }}
        />
        <TextField label={captchaPrompt || "Captcha"} required fullWidth margin="normal" value={captchaAnswer} onChange={(e) => setCaptchaAnswer(e.target.value)} />
        {error && (
          <Alert severity="error" sx={{ mt: 2 }}>
            {error}
          </Alert>
        )}
        {success && (
          <Alert severity="success" sx={{ mt: 2 }}>
            {success}
          </Alert>
        )}
        <Button variant="contained" size="large" color="primary" fullWidth type="submit" disabled={loading} sx={{ mt: 1 }}>
          {loading ? "Registering..." : "Register"}
        </Button>
        <Button variant="text" fullWidth sx={{ mt: 1 }} onClick={loadCaptcha}>
          Reload Captcha
        </Button>
      </form>
      <Box display="flex" justifyContent="flex-end" mt={2}>
        <Link href="/login" underline="hover">
          Already have an account?
        </Link>
      </Box>
    </AuthLayout>
  )
}

export default RegisterPage

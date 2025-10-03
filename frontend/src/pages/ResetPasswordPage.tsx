import React from "react"
import { TextField, Button, Typography, Box, LinearProgress } from "@mui/material"
import { useState } from "react"
import { resetPassword, getCaptcha } from "../api/auth"

const ResetPasswordPage: React.FC = () => {
  const [password, setPassword] = useState("")
  const [error, setError] = useState("")
  const [success, setSuccess] = useState("")
  const [loading, setLoading] = useState(false)
  const [captchaPrompt, setCaptchaPrompt] = useState("")
  const [captchaToken, setCaptchaToken] = useState("")
  const [captchaAnswer, setCaptchaAnswer] = useState("")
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
    let s = 0
    if (password.length >= 8) s += 30
    if (/[A-Z]/.test(password)) s += 20
    if (/[a-z]/.test(password)) s += 20
    if (/[0-9]/.test(password)) s += 15
    if (/[^A-Za-z0-9]/.test(password)) s += 15
    setStrength(Math.min(s, 100))
  }, [password])
  // In a real app, get token from query params
  const token = new URLSearchParams(window.location.search).get("token") || ""

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    setError("")
    setSuccess("")
    if (!password) {
      setError("Password is required")
      return
    }
    setLoading(true)
    try {
      await resetPassword(token, password, captchaToken, captchaAnswer)
      setSuccess("Password reset successful! You can now log in.")
      loadCaptcha()
    } catch (err: any) {
      setError(err.response?.data?.message || "Reset failed")
    } finally {
      setLoading(false)
    }
  }

  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Reset Password
      </Typography>
      <form onSubmit={handleSubmit}>
        <TextField label="New Password" type="password" fullWidth margin="normal" value={password} onChange={(e) => setPassword(e.target.value)} />
        <Box sx={{ mt: 1 }}>
          <LinearProgress variant="determinate" value={strength} />
          <Typography variant="caption" color="text.secondary">
            Password strength: {strength}%
          </Typography>
        </Box>
        {error && <Typography color="error">{error}</Typography>}
        {success && <Typography color="primary">{success}</Typography>}
        <TextField label={captchaPrompt || "Captcha"} required fullWidth margin="normal" value={captchaAnswer} onChange={(e) => setCaptchaAnswer(e.target.value)} />
        <Button variant="contained" color="primary" fullWidth type="submit" disabled={loading}>
          {loading ? "Resetting..." : "Reset Password"}
        </Button>
        <Button variant="text" fullWidth sx={{ mt: 1 }} onClick={loadCaptcha}>
          Reload Captcha
        </Button>
      </form>
      <Button href="/login" color="secondary">
        Back to Login
      </Button>
    </Box>
  )
}

export default ResetPasswordPage

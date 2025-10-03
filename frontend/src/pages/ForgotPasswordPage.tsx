import React from "react"
import { forgotPassword, getCaptcha } from "../api/auth"
import { TextField, Button, Typography, Box, Alert, Link } from "@mui/material"
import AuthLayout from "../components/AuthLayout"
import { useState } from "react"

const ForgotPasswordPage: React.FC = () => {
  const [email, setEmail] = useState("")
  const [error, setError] = useState("")
  const [success, setSuccess] = useState("")
  const [loading, setLoading] = useState(false)
  const [captchaPrompt, setCaptchaPrompt] = useState("")
  const [captchaToken, setCaptchaToken] = useState("")
  const [captchaAnswer, setCaptchaAnswer] = useState("")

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

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault()
    setError("")
    setSuccess("")
    if (!email) {
      setError("Email is required")
      return
    }
    setLoading(true)
    try {
      await forgotPassword(email, captchaToken, captchaAnswer)
      setSuccess("Password reset link sent! Check your email.")
      loadCaptcha()
    } catch (err: any) {
      setError(err.response?.data?.message || "Request failed")
    } finally {
      setLoading(false)
    }
  }

  return (
    <AuthLayout title="Forgot your password?">
      <Typography variant="body2" color="text.secondary">
        Enter your email and we'll send you a link to reset your password.
      </Typography>
      <form onSubmit={handleSubmit} noValidate>
        <TextField label="Email" type="email" required fullWidth margin="normal" value={email} onChange={(e) => setEmail(e.target.value)} />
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
          {loading ? "Sending..." : "Send Reset Link"}
        </Button>
        <Button variant="text" fullWidth sx={{ mt: 1 }} onClick={loadCaptcha}>
          Reload Captcha
        </Button>
      </form>
      <Box display="flex" justifyContent="flex-end" mt={2}>
        <Link href="/login" underline="hover">
          Back to login
        </Link>
      </Box>
    </AuthLayout>
  )
}

export default ForgotPasswordPage

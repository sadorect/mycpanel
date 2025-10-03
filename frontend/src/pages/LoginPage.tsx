import React from "react"
import { TextField, Button, Typography, Box, Alert, InputAdornment, IconButton, Link } from "@mui/material"
import Visibility from "@mui/icons-material/Visibility"
import VisibilityOff from "@mui/icons-material/VisibilityOff"
import AuthLayout from "../components/AuthLayout"
import { useState } from "react"
import { login, resendActivation, getCaptcha } from "../api/auth"

const LoginPage: React.FC = () => {
  const [email, setEmail] = useState("")
  const [password, setPassword] = useState("")
  const [error, setError] = useState("")
  const [loading, setLoading] = useState(false)
  const [showResendActivation, setShowResendActivation] = useState(false)
  const [resendLoading, setResendLoading] = useState(false)
  const [resendSuccess, setResendSuccess] = useState("")
  const [showPassword, setShowPassword] = useState(false)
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
    setShowResendActivation(false)
    setResendSuccess("")
    if (!email || !password) {
      setError("Email and password are required")
      return
    }
    setLoading(true)
    try {
      const res = await login(email, password, captchaToken, captchaAnswer)
      localStorage.setItem("token", res.data.token)
      window.location.href = "/dashboard"
    } catch (err: any) {
      const errorMessage = err.response?.data?.message || "Login failed"
      setError(errorMessage)
      // Show resend activation option if account not activated
      if (errorMessage.includes("not activated")) {
        setShowResendActivation(true)
      }
    } finally {
      setLoading(false)
    }
  }

  const handleResendActivation = async () => {
    if (!email) {
      setError("Please enter your email address")
      return
    }
    setResendLoading(true)
    setError("")
    try {
      await resendActivation(email)
      setResendSuccess("Activation email sent! Check your email and mailpit interface.")
      setShowResendActivation(false)
      loadCaptcha()
    } catch (err: any) {
      setError(err.response?.data?.message || "Failed to resend activation email")
    } finally {
      setResendLoading(false)
    }
  }

  return (
    <AuthLayout title="Welcome back">
      <form onSubmit={handleSubmit} noValidate>
        <TextField label="Email" type="email" required fullWidth margin="normal" value={email} onChange={(e) => setEmail(e.target.value)} />
        <TextField
          label="Password"
          type={showPassword ? "text" : "password"}
          required
          fullWidth
          margin="normal"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          InputProps={{
            endAdornment: (
              <InputAdornment position="end">
                <IconButton aria-label="toggle password visibility" onClick={() => setShowPassword((s) => !s)} edge="end">
                  {showPassword ? <VisibilityOff /> : <Visibility />}
                </IconButton>
              </InputAdornment>
            ),
          }}
        />
        {error && (
          <Alert severity="error" sx={{ mt: 2 }}>
            {error}
          </Alert>
        )}
        {resendSuccess && (
          <Alert severity="success" sx={{ mt: 2 }}>
            {resendSuccess}
          </Alert>
        )}
        {showResendActivation && (
          <Box mt={2}>
            <Typography variant="body2" color="text.secondary" gutterBottom>
              Your account needs to be activated. Didn't receive the email?
            </Typography>
            <Button variant="outlined" color="primary" fullWidth onClick={handleResendActivation} disabled={resendLoading} sx={{ mb: 2 }}>
              {resendLoading ? "Sending..." : "Resend Activation Email"}
            </Button>
          </Box>
        )}
        <TextField
          label={captchaPrompt || "Captcha"}
          required
          fullWidth
          margin="normal"
          value={captchaAnswer}
          onChange={(e) => setCaptchaAnswer(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") handleSubmit(e as any)
          }}
        />
        <Button
          variant="contained"
          size="large"
          color="primary"
          fullWidth
          type="submit"
          disabled={loading}
          sx={{ mt: 1 }}
          onKeyDown={(e) => {
            if ((e as any).key === "Enter") handleSubmit(e as any)
          }}
        >
          {loading ? "Logging in..." : "Login"}
        </Button>
        <Button variant="text" fullWidth sx={{ mt: 1 }} onClick={loadCaptcha}>
          Reload Captcha
        </Button>
      </form>
      <Box display="flex" justifyContent="space-between" mt={2}>
        <Link href="/forgot-password" underline="hover">
          Forgot password?
        </Link>
        <Link href="/register" underline="hover">
          Create an account
        </Link>
      </Box>
    </AuthLayout>
  )
}

export default LoginPage

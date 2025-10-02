import React from "react"
import { TextField, Button, Typography, Box, Alert } from "@mui/material"
import { useState } from "react"
import { login, resendActivation } from "../api/auth"

const LoginPage: React.FC = () => {
  const [email, setEmail] = useState("")
  const [password, setPassword] = useState("")
  const [error, setError] = useState("")
  const [loading, setLoading] = useState(false)
  const [showResendActivation, setShowResendActivation] = useState(false)
  const [resendLoading, setResendLoading] = useState(false)
  const [resendSuccess, setResendSuccess] = useState("")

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
      const res = await login(email, password)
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
    } catch (err: any) {
      setError(err.response?.data?.message || "Failed to resend activation email")
    } finally {
      setResendLoading(false)
    }
  }

  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Login
      </Typography>
      <form onSubmit={handleSubmit}>
        <TextField label="Email" fullWidth margin="normal" value={email} onChange={(e) => setEmail(e.target.value)} />
        <TextField label="Password" type="password" fullWidth margin="normal" value={password} onChange={(e) => setPassword(e.target.value)} />
        {error && <Alert severity="error" sx={{ mt: 2 }}>{error}</Alert>}
        {resendSuccess && <Alert severity="success" sx={{ mt: 2 }}>{resendSuccess}</Alert>}
        {showResendActivation && (
          <Box mt={2}>
            <Typography variant="body2" color="text.secondary" gutterBottom>
              Your account needs to be activated. Didn't receive the email?
            </Typography>
            <Button 
              variant="outlined" 
              color="primary" 
              fullWidth 
              onClick={handleResendActivation}
              disabled={resendLoading}
              sx={{ mb: 2 }}
            >
              {resendLoading ? "Sending..." : "Resend Activation Email"}
            </Button>
          </Box>
        )}
        <Button variant="contained" color="primary" fullWidth type="submit" disabled={loading}>
          {loading ? "Logging in..." : "Login"}
        </Button>
      </form>
      <Button href="/forgot-password" color="secondary">
        Forgot Password?
      </Button>
      <Button href="/register" color="secondary">
        Register
      </Button>
    </Box>
  )
}

export default LoginPage

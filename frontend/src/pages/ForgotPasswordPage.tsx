import React from "react"
import { TextField, Button, Typography, Box } from "@mui/material"
import { useState } from "react"
import { forgotPassword } from "../api/auth"

const ForgotPasswordPage: React.FC = () => {
  const [email, setEmail] = useState("")
  const [error, setError] = useState("")
  const [success, setSuccess] = useState("")
  const [loading, setLoading] = useState(false)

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
      await forgotPassword(email)
      setSuccess("Password reset link sent! Check your email.")
    } catch (err: any) {
      setError(err.response?.data?.message || "Request failed")
    } finally {
      setLoading(false)
    }
  }

  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Forgot Password
      </Typography>
      <form onSubmit={handleSubmit}>
        <TextField label="Email" fullWidth margin="normal" value={email} onChange={(e) => setEmail(e.target.value)} />
        {error && <Typography color="error">{error}</Typography>}
        {success && <Typography color="primary">{success}</Typography>}
        <Button variant="contained" color="primary" fullWidth type="submit" disabled={loading}>
          {loading ? "Sending..." : "Send Reset Link"}
        </Button>
      </form>
      <Button href="/login" color="secondary">
        Back to Login
      </Button>
    </Box>
  )
}

export default ForgotPasswordPage

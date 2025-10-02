import React from "react"
import { TextField, Button, Typography, Box } from "@mui/material"
import { useState } from "react"
import { resetPassword } from "../api/auth"

const ResetPasswordPage: React.FC = () => {
  const [password, setPassword] = useState("")
  const [error, setError] = useState("")
  const [success, setSuccess] = useState("")
  const [loading, setLoading] = useState(false)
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
      await resetPassword(token, password)
      setSuccess("Password reset successful! You can now log in.")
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
        {error && <Typography color="error">{error}</Typography>}
        {success && <Typography color="primary">{success}</Typography>}
        <Button variant="contained" color="primary" fullWidth type="submit" disabled={loading}>
          {loading ? "Resetting..." : "Reset Password"}
        </Button>
      </form>
      <Button href="/login" color="secondary">
        Back to Login
      </Button>
    </Box>
  )
}

export default ResetPasswordPage

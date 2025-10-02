import React, { useEffect, useState } from "react"
import { Typography, Box, Button, Alert, CircularProgress } from "@mui/material"
import axios from "axios"

const API_BASE = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"

const ActivationPage: React.FC = () => {
  const [loading, setLoading] = useState(true)
  const [success, setSuccess] = useState(false)
  const [error, setError] = useState("")

  useEffect(() => {
    const activateAccount = async () => {
      const urlParams = new URLSearchParams(window.location.search)
      const token = urlParams.get("token")

      if (!token) {
        setError("Invalid activation link")
        setLoading(false)
        return
      }

      try {
        await axios.post(`${API_BASE}/auth/activate`, { token })
        setSuccess(true)
      } catch (err: any) {
        setError(err.response?.data?.message || "Activation failed")
      } finally {
        setLoading(false)
      }
    }

    activateAccount()
  }, [])

  return (
    <Box mt={8} textAlign="center">
      <Typography variant="h4" gutterBottom>
        Account Activation
      </Typography>
      
      {loading && (
        <Box>
          <CircularProgress />
          <Typography variant="body1" sx={{ mt: 2 }}>
            Activating your account...
          </Typography>
        </Box>
      )}
      
      {success && (
        <Box>
          <Alert severity="success" sx={{ mb: 2 }}>
            Your account has been successfully activated!
          </Alert>
          <Typography variant="body1" gutterBottom>
            You can now log in to your account.
          </Typography>
          <Button variant="contained" color="primary" href="/login">
            Go to Login
          </Button>
        </Box>
      )}
      
      {error && (
        <Box>
          <Alert severity="error" sx={{ mb: 2 }}>
            {error}
          </Alert>
          <Typography variant="body1" gutterBottom>
            Please try requesting a new activation email.
          </Typography>
          <Button variant="contained" color="primary" href="/login">
            Back to Login
          </Button>
        </Box>
      )}
    </Box>
  )
}

export default ActivationPage

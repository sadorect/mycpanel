import React, { useEffect, useState } from "react"
import { Typography, Box, Button, TextField, Alert, Divider, Chip, Stack } from "@mui/material"
import { getProfile, changePassword } from "../api/auth"

const ProfilePage: React.FC = () => {
  const [profile, setProfile] = useState<any>(null)
  const [error, setError] = useState("")
  const [success, setSuccess] = useState("")
  const [currentPassword, setCurrentPassword] = useState("")
  const [newPassword, setNewPassword] = useState("")
  const [changing, setChanging] = useState(false)

  useEffect(() => {
    const token = localStorage.getItem("token")
    if (!token) {
      setError("Not authenticated")
      return
    }
    getProfile(token)
      .then((res) => {
        setProfile(res.data)
        try {
          localStorage.setItem("profile", JSON.stringify(res.data))
        } catch {}
      })
      .catch((err) => setError(err.response?.data?.message || "Failed to fetch profile"))
  }, [])

  const handleChangePassword = async (e: React.FormEvent) => {
    e.preventDefault()
    setError("")
    setSuccess("")
    const token = localStorage.getItem("token")
    if (!token) {
      setError("Not authenticated")
      return
    }
    if (!currentPassword || !newPassword) {
      setError("Please fill current and new passwords")
      return
    }
    setChanging(true)
    try {
      await changePassword(token, currentPassword, newPassword)
      setSuccess("Password changed successfully")
      setCurrentPassword("")
      setNewPassword("")
    } catch (err: any) {
      setError(err.response?.data?.message || "Failed to change password")
    } finally {
      setChanging(false)
    }
  }

  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Profile
      </Typography>
      {error && !success && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}
      {success && (
        <Alert severity="success" sx={{ mb: 2 }}>
          {success}
        </Alert>
      )}
      {profile ? (
        <>
          <Typography>Username: {profile.username}</Typography>
          <Typography>Email: {profile.email}</Typography>
          <Stack direction="row" spacing={1} sx={{ my: 1 }}>
            <Chip label={profile.role === "admin" || profile.role_id === 1 || profile.is_admin ? "Admin" : "User"} color={profile.role === "admin" || profile.role_id === 1 || profile.is_admin ? "primary" : "default"} size="small" />
            <Chip label={profile.is_active ? "Active" : "Inactive"} color={profile.is_active ? "success" : "default"} size="small" variant={profile.is_active ? "filled" : "outlined"} />
          </Stack>
          <Divider sx={{ my: 3 }} />
          <Typography variant="h6" gutterBottom>
            Change Password
          </Typography>
          <Box component="form" onSubmit={handleChangePassword} sx={{ maxWidth: 420 }}>
            <TextField label="Current Password" type="password" fullWidth margin="normal" value={currentPassword} onChange={(e) => setCurrentPassword(e.target.value)} />
            <TextField label="New Password" type="password" fullWidth margin="normal" value={newPassword} onChange={(e) => setNewPassword(e.target.value)} helperText="Use at least 8 characters" />
            <Button type="submit" variant="contained" disabled={changing}>
              {" "}
              {changing ? "Saving..." : "Update Password"}{" "}
            </Button>
          </Box>
        </>
      ) : (
        !error && <Typography>Loading...</Typography>
      )}
      <Button href="/dashboard" color="primary">
        Back to Dashboard
      </Button>
    </Box>
  )
}

export default ProfilePage

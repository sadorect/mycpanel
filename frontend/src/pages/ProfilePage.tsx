import React, { useEffect, useState } from "react"
import { Typography, Box, Button } from "@mui/material"
import { getProfile } from "../api/auth"

const ProfilePage: React.FC = () => {
  const [profile, setProfile] = useState<any>(null)
  const [error, setError] = useState("")

  useEffect(() => {
    const token = localStorage.getItem("token")
    if (!token) {
      setError("Not authenticated")
      return
    }
    getProfile(token)
      .then((res) => setProfile(res.data))
      .catch((err) => setError(err.response?.data?.message || "Failed to fetch profile"))
  }, [])

  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Profile
      </Typography>
      {error && <Typography color="error">{error}</Typography>}
      {profile ? (
        <>
          <Typography>Username: {profile.username}</Typography>
          <Typography>Email: {profile.email}</Typography>
          <Typography>Role: {profile.role_id}</Typography>
          <Typography>Status: {profile.is_active ? "Active" : "Inactive"}</Typography>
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

import React from "react"
import { Typography, Box, Button } from "@mui/material"

const DashboardPage: React.FC = () => {
  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Dashboard
      </Typography>
      <Typography>Welcome to your control panel dashboard.</Typography>
      <Button href="/profile" color="primary">
        Profile
      </Button>
      <Button href="/files" color="primary">
        Files
      </Button>
      <Button href="/login" color="secondary">
        Logout
      </Button>
    </Box>
  )
}

export default DashboardPage

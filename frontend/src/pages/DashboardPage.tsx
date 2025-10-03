import React from "react"
import { Typography, Box } from "@mui/material"

const DashboardPage: React.FC = () => {
  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Dashboard
      </Typography>
      <Typography>Welcome to your control panel dashboard.</Typography>
      {/* Navigation is available in the left drawer */}
    </Box>
  )
}

export default DashboardPage

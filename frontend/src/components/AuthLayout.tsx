import React from "react"
import { Box, Container, Paper, Typography } from "@mui/material"

type Props = {
  title?: string
  maxWidth?: number
  children: React.ReactNode
}

const AuthLayout: React.FC<Props> = ({ title, maxWidth = 520, children }) => {
  return (
    <Box sx={{ minHeight: "100vh", display: "flex", alignItems: "center", justifyContent: "center", background: (theme) => (theme.palette.mode === "dark" ? "#121212" : "#f5f7fb"), p: 2 }}>
      <Container maxWidth={false} disableGutters sx={{ maxWidth }}>
        <Paper elevation={3} sx={{ p: { xs: 3, sm: 4 }, borderRadius: 2 }}>
          {title && (
            <Typography variant="h4" gutterBottom sx={{ textAlign: "center" }}>
              {title}
            </Typography>
          )}
          {children}
        </Paper>
      </Container>
    </Box>
  )
}

export default AuthLayout

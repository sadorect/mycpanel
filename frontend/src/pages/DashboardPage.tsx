import React, { useEffect, useMemo, useState } from "react"
import { Typography, Box, Card, CardHeader, CardContent, LinearProgress, Stack, Chip, Button, Dialog, DialogTitle, DialogContent } from "@mui/material"
import ReactMarkdown from "react-markdown"
import { fetchProgressDoc } from "../api/auth"

type Milestone = {
  title: string
  items: { label: string; done: boolean }[]
}

const DashboardPage: React.FC = () => {
  const [doc, setDoc] = useState<string>("")
  const [error, setError] = useState<string>("")
  const [open, setOpen] = useState(false)
  const isAdmin = useMemo(() => {
    try {
      const raw = localStorage.getItem("profile")
      if (!raw) return false
      const p = JSON.parse(raw)
      return !!(p.role === "admin" || p.role_id === 1 || p.is_admin)
    } catch {
      return false
    }
  }, [])

  useEffect(() => {
    const load = async () => {
      try {
        const token = localStorage.getItem("token") || ""
        if (isAdmin) {
          const r = await fetchProgressDoc(token)
          // Axios returns data as string when responseType=text
          setDoc(typeof r.data === "string" ? r.data : String(r.data))
        }
      } catch (e: any) {
        setError(e?.response?.data?.message || "Failed to load progress doc")
      }
    }
    load()
  }, [isAdmin])

  // Compute a simple project progress based on doc-known milestones
  const milestones: Milestone[] = useMemo(
    () => [
      {
        title: "Auth",
        items: [
          { label: "Register/Login/Activate/Resend/Reset", done: true },
          { label: "Captcha on all auth flows", done: true },
          { label: "Availability checks + strength meter", done: true },
          { label: "Change password + profile badges", done: true },
        ],
      },
      {
        title: "Files",
        items: [
          { label: "Per-user roots + CRUD + previews", done: true },
          { label: "Edit/write with backup", done: true },
          { label: "Zip/download/raw endpoints", done: true },
          { label: "Audit logging", done: true },
        ],
      },
      {
        title: "Admin",
        items: [
          { label: "Users management actions", done: true },
          { label: "Browse other users' files", done: true },
          { label: "File audit viewer", done: true },
          { label: "System health checks", done: true },
        ],
      },
      {
        title: "Observability & Safety",
        items: [
          { label: "Route guards + Axios 401 handling", done: true },
          { label: "Improved backend error reporting", done: true },
        ],
      },
      {
        title: "Planned",
        items: [
          { label: "Files pagination/virtualization/bulk ops", done: false },
          { label: "Toasts and UI polish", done: false },
          { label: "Rate limiting + input validation", done: false },
          { label: "HTML email templates", done: false },
          { label: "Tests + API docs expansion", done: false },
        ],
      },
    ],
    []
  )

  const totals = milestones
    .flatMap((m) => m.items)
    .reduce(
      (acc, it) => {
        acc.total += 1
        if (it.done) acc.done += 1
        return acc
      },
      { done: 0, total: 0 }
    )

  const percent = totals.total ? Math.round((totals.done / totals.total) * 100) : 0

  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Dashboard
      </Typography>

      <Stack spacing={3}>
        <Card>
          <CardHeader title="Project Progress" subheader={`${totals.done}/${totals.total} tasks completed`} action={<Chip label={`${percent}%`} color={percent === 100 ? "success" : "primary"} />} />
          <CardContent>
            <Box sx={{ display: "flex", alignItems: "center", gap: 2 }}>
              <Box sx={{ flexGrow: 1 }}>
                <LinearProgress variant="determinate" value={percent} />
              </Box>
              <Button variant="outlined" size="small" onClick={() => setOpen(true)}>
                View details
              </Button>
            </Box>

            <Stack direction={{ xs: "column", md: "row" }} spacing={2} sx={{ mt: 2 }}>
              {milestones.map((m) => (
                <Box key={m.title} sx={{ flex: 1, minWidth: 220 }}>
                  <Typography variant="subtitle1" gutterBottom>
                    {m.title}
                  </Typography>
                  <Stack spacing={1}>
                    {m.items.map((it) => (
                      <Stack key={it.label} direction="row" spacing={1} alignItems="center">
                        <Chip size="small" label={it.done ? "Done" : "Planned"} color={it.done ? "success" : "default"} variant={it.done ? "filled" : "outlined"} />
                        <Typography variant="body2">{it.label}</Typography>
                      </Stack>
                    ))}
                  </Stack>
                </Box>
              ))}
            </Stack>
          </CardContent>
        </Card>

        {isAdmin ? (
          <Card>
            <CardHeader title="Development Progress Document" subheader="Live from docs/DEVELOPMENT_PROGRESS.md" />
            <CardContent>
              {error ? (
                <Typography color="error">{error}</Typography>
              ) : doc ? (
                <Box sx={{ maxHeight: 400, overflow: "auto", border: "1px solid", borderColor: "divider", borderRadius: 1, p: 2 }}>
                  <ReactMarkdown>{doc}</ReactMarkdown>
                </Box>
              ) : (
                <Typography variant="body2" color="text.secondary">
                  Loading…
                </Typography>
              )}
            </CardContent>
          </Card>
        ) : (
          <Card>
            <CardHeader title="Development Progress" subheader="Admin-only document access" />
            <CardContent>
              <Typography variant="body2" color="text.secondary">
                You don’t have permission to view the full progress document. Contact an administrator if you need access.
              </Typography>
            </CardContent>
          </Card>
        )}
      </Stack>

      <Dialog open={open} onClose={() => setOpen(false)} maxWidth="md" fullWidth>
        <DialogTitle>Project Progress Details</DialogTitle>
        <DialogContent>
          <Stack spacing={2} sx={{ mt: 1 }}>
            {milestones.map((m) => (
              <Box key={m.title}>
                <Typography variant="h6">{m.title}</Typography>
                <Stack sx={{ mt: 1 }} spacing={1}>
                  {m.items.map((it) => (
                    <Stack key={it.label} direction="row" spacing={1} alignItems="center">
                      <Chip size="small" label={it.done ? "Done" : "Planned"} color={it.done ? "success" : "default"} variant={it.done ? "filled" : "outlined"} />
                      <Typography variant="body2">{it.label}</Typography>
                    </Stack>
                  ))}
                </Stack>
              </Box>
            ))}
          </Stack>
        </DialogContent>
      </Dialog>
    </Box>
  )
}

export default DashboardPage

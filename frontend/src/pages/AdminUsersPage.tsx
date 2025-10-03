import React, { useEffect, useState } from "react"
import { Box, Typography, Table, TableHead, TableRow, TableCell, TableBody, Alert, Select, MenuItem, FormControl, InputLabel, Stack, Chip, Button, Dialog, DialogTitle, DialogContent, DialogActions, TextField } from "@mui/material"
import { getAllUsers, adminSetActive, adminSetRole, adminResendActivation, adminSendReset, adminListFileAudit } from "../api/auth"
import http from "../api/http"
import { listFiles } from "../api/files"
import { useNotifications } from "../components/Notifications"

const AdminUsersPage: React.FC = () => {
  const formatDetails = (details: any) => {
    if (!details || typeof details !== "object") return ""
    try {
      const vals = Object.values(details).filter(Boolean) as string[]
      return vals.length ? `: ${vals.join(", ")}` : ""
    } catch {
      return ""
    }
  }
  const [users, setUsers] = useState<any[]>([])
  const [error, setError] = useState("")
  const [selectedUser, setSelectedUser] = useState<number | "">("")
  const [sample, setSample] = useState<any>(null)
  const [auditOpen, setAuditOpen] = useState(false)
  const [audit, setAudit] = useState<{ items: any[]; total: number } | null>(null)
  const [filters, setFilters] = useState<{ userId?: number; action?: string; from?: string; to?: string }>({})
  const [actionSel, setActionSel] = useState<Record<number, string>>({})
  const [confirmOpen, setConfirmOpen] = useState(false)
  const [confirmText, setConfirmText] = useState("")
  const [confirmCtx, setConfirmCtx] = useState<{ user: any; value: string } | null>(null)
  const [health, setHealth] = useState<{ db: any; redis: any; smtp: any } | null>(null)
  const { notify } = useNotifications()

  useEffect(() => {
    const token = localStorage.getItem("token") || ""
    if (!token) {
      setError("Not authenticated")
      return
    }
    getAllUsers(token)
      .then((r) => setUsers(r.data.users))
      .catch((e) => setError(e.response?.data?.message || "Failed to load users"))
    // Load health
    http
      .get("/admin/health", { headers: { Authorization: `Bearer ${token}` } })
      .then((r) => setHealth(r.data))
      .catch(() => setHealth(null))
  }, [])

  const previewFiles = async () => {
    setSample(null)
    setError("")
    try {
      const token = localStorage.getItem("token") || ""
      const res = await listFiles(token, ".", typeof selectedUser === "number" ? selectedUser : undefined)
      setSample(res.data)
    } catch (e: any) {
      setError(e.response?.data?.message || "Failed to list files")
    }
  }

  const toggleActive = async (uid: number, active: boolean) => {
    setError("")
    try {
      const token = localStorage.getItem("token") || ""
      await adminSetActive(token, uid, active)
      const r = await getAllUsers(token)
      setUsers(r.data.users)
      notify({ message: `User ${active ? "activated" : "deactivated"}`, severity: "success" })
    } catch (e: any) {
      const details = e.response?.data?.errors
      const msg = (e.response?.data?.message || "Failed to update active state") + formatDetails(details)
      setError(msg)
      notify({ message: msg, severity: "error" })
    }
  }

  const changeRole = async (uid: number, roleId: number) => {
    setError("")
    try {
      const token = localStorage.getItem("token") || ""
      await adminSetRole(token, uid, roleId)
      const r = await getAllUsers(token)
      setUsers(r.data.users)
      notify({ message: "Role updated", severity: "success" })
    } catch (e: any) {
      const details = e.response?.data?.errors
      const msg = (e.response?.data?.message || "Failed to update role") + formatDetails(details)
      setError(msg)
      notify({ message: msg, severity: "error" })
    }
  }

  const resendActivation = async (uid: number) => {
    setError("")
    try {
      const token = localStorage.getItem("token") || ""
      await adminResendActivation(token, uid)
      notify({ message: "Activation email sent", severity: "success" })
    } catch (e: any) {
      const details = e.response?.data?.errors
      const msg = (e.response?.data?.message || "Failed to send activation") + formatDetails(details)
      setError(msg)
      notify({ message: msg, severity: "error" })
    }
  }

  const sendReset = async (uid: number) => {
    setError("")
    try {
      const token = localStorage.getItem("token") || ""
      await adminSendReset(token, uid)
      notify({ message: "Reset email sent", severity: "success" })
    } catch (e: any) {
      const details = e.response?.data?.errors
      const msg = (e.response?.data?.message || "Failed to send reset") + formatDetails(details)
      setError(msg)
      notify({ message: msg, severity: "error" })
    }
  }

  const openAudit = async () => {
    setAuditOpen(true)
    try {
      const token = localStorage.getItem("token") || ""
      const r = await adminListFileAudit(token, { ...filters, limit: 100, offset: 0 })
      setAudit(r.data)
      if ((r.data?.items || []).length === 0) notify({ message: "No audit records for current filters", severity: "info" })
    } catch (e: any) {
      const details = e.response?.data?.errors
      const msg = (e.response?.data?.message || "Failed to load audit") + formatDetails(details)
      setError(msg)
      notify({ message: msg, severity: "error" })
    }
  }

  const buildConfirmText = (u: any, value: string) => {
    switch (value) {
      case "make-admin":
        return `Make ${u.username} an admin?`
      case "make-user":
        return `Change ${u.username} to a regular user?`
      case "activate":
        return `Activate ${u.username}'s account?`
      case "deactivate":
        return `Deactivate ${u.username}'s account?`
      case "resend-activation":
        return `Resend activation email to ${u.username}?`
      case "send-reset":
        return `Send password reset email to ${u.username}?`
      default:
        return "Proceed with action?"
    }
  }

  const handleActionChange = (u: any, value: string) => {
    if (!value) return
    setConfirmText(buildConfirmText(u, value))
    setConfirmCtx({ user: u, value })
    setConfirmOpen(true)
  }

  const handleConfirm = async () => {
    if (!confirmCtx) return
    const { user: u, value } = confirmCtx
    try {
      if (value === "make-admin") await changeRole(u.id, 1)
      else if (value === "make-user") await changeRole(u.id, 2)
      else if (value === "activate") await toggleActive(u.id, true)
      else if (value === "deactivate") await toggleActive(u.id, false)
      else if (value === "resend-activation") await resendActivation(u.id)
      else if (value === "send-reset") await sendReset(u.id)
    } finally {
      setConfirmOpen(false)
      setConfirmCtx(null)
      setActionSel((prev) => ({ ...prev, [u.id]: "" }))
    }
  }

  const handleCancel = () => {
    if (confirmCtx) {
      setActionSel((prev) => ({ ...prev, [confirmCtx.user.id]: "" }))
    }
    setConfirmOpen(false)
    setConfirmCtx(null)
  }

  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Users
      </Typography>
      {health && (
        <Stack direction={{ xs: "column", sm: "row" }} spacing={2} sx={{ mb: 2 }}>
          <Chip label={`DB: ${health.db.ok ? "OK" : "DOWN"}`} color={health.db.ok ? ("success" as any) : ("error" as any)} variant={health.db.ok ? "filled" : "outlined"} />
          <Chip label={`Redis: ${health.redis.ok ? "OK" : "DOWN"}`} color={health.redis.ok ? ("success" as any) : ("error" as any)} variant={health.redis.ok ? "filled" : "outlined"} />
          <Chip label={`SMTP: ${health.smtp.ok ? "OK" : "DOWN"}`} color={health.smtp.ok ? ("success" as any) : ("error" as any)} variant={health.smtp.ok ? "filled" : "outlined"} />
          <Button
            size="small"
            onClick={async () => {
              const token = localStorage.getItem("token") || ""
              try {
                const r = await http.get("/admin/health", { headers: { Authorization: `Bearer ${token}` } })
                setHealth(r.data)
              } catch {}
            }}
          >
            Refresh
          </Button>
          <Button
            size="small"
            variant="outlined"
            onClick={async () => {
              const token = localStorage.getItem("token") || ""
              try {
                const r = await http.post(
                  "/admin/test-email",
                  {},
                  {
                    headers: { Authorization: `Bearer ${token}` },
                  }
                )
                notify({ message: r.data?.message || "Test email sent", severity: "success" })
              } catch (e: any) {
                notify({ message: e.response?.data?.message || "Test email failed", severity: "error" })
              }
            }}
          >
            Send Test Email
          </Button>
        </Stack>
      )}
      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}
      <Table size="small" sx={{ mb: 3 }}>
        <TableHead>
          <TableRow>
            <TableCell>ID</TableCell>
            <TableCell>Username</TableCell>
            <TableCell>Email</TableCell>
            <TableCell>Role</TableCell>
            <TableCell>Status</TableCell>
            <TableCell>Created</TableCell>
            <TableCell>Actions</TableCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {users.map((u) => (
            <TableRow key={u.id}>
              <TableCell>{u.id}</TableCell>
              <TableCell>{u.username}</TableCell>
              <TableCell>{u.email}</TableCell>
              <TableCell>
                <Chip size="small" label={u.role_id === 1 ? "Admin" : "User"} color={u.role_id === 1 ? "primary" : "default"} />
              </TableCell>
              <TableCell>
                <Chip size="small" label={u.is_active ? "Active" : "Inactive"} color={u.is_active ? "success" : "default"} variant={u.is_active ? "filled" : "outlined"} />
              </TableCell>
              <TableCell>{u.created_at ? new Date(u.created_at).toLocaleString() : "-"}</TableCell>
              <TableCell>
                <FormControl size="small" sx={{ minWidth: 160 }}>
                  <InputLabel id={`action-label-${u.id}`}>Action</InputLabel>
                  <Select
                    labelId={`action-label-${u.id}`}
                    label="Action"
                    value={actionSel[u.id] ?? ""}
                    onChange={(e) => {
                      const val = e.target.value as string
                      setActionSel((prev) => ({ ...prev, [u.id]: val }))
                      handleActionChange(u, val)
                    }}
                  >
                    <MenuItem value="">
                      <em>None</em>
                    </MenuItem>
                    {u.role_id === 1 ? <MenuItem value="make-user">Make User</MenuItem> : <MenuItem value="make-admin">Make Admin</MenuItem>}
                    {u.is_active ? <MenuItem value="deactivate">Deactivate</MenuItem> : <MenuItem value="activate">Activate</MenuItem>}
                    {!u.is_active && <MenuItem value="resend-activation">Resend Activation</MenuItem>}
                    <MenuItem value="send-reset">Send Reset</MenuItem>
                  </Select>
                </FormControl>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>

      <Stack direction="row" spacing={2} alignItems="center">
        <FormControl size="small" sx={{ minWidth: 240 }}>
          <InputLabel id="user-select-label">Browse files as</InputLabel>
          <Select labelId="user-select-label" label="Browse files as" value={selectedUser} onChange={(e) => setSelectedUser(e.target.value as any)}>
            <MenuItem value="">
              <em>None</em>
            </MenuItem>
            {users.map((u) => (
              <MenuItem key={u.id} value={u.id}>
                {u.username} (#{u.id})
              </MenuItem>
            ))}
          </Select>
        </FormControl>
        <Button variant="contained" onClick={previewFiles} disabled={selectedUser === ""}>
          Preview root
        </Button>
      </Stack>

      <Stack direction="row" spacing={2} sx={{ mt: 2 }}>
        <Button variant="outlined" onClick={openAudit}>
          View File Audit
        </Button>
      </Stack>

      {sample && (
        <Box sx={{ mt: 2 }}>
          <Typography variant="h6">Root items for user #{String(selectedUser)}</Typography>
          <ul>
            {sample.items.map((it: any) => (
              <li key={it.name}>
                {it.isDir ? "📁" : "📄"} {it.name}
              </li>
            ))}
          </ul>
        </Box>
      )}

      <Dialog open={auditOpen} onClose={() => setAuditOpen(false)} maxWidth="md" fullWidth>
        <DialogTitle>File Audit</DialogTitle>
        <DialogContent>
          <Stack direction="row" spacing={2} sx={{ mb: 2 }}>
            <TextField size="small" label="User ID" value={filters.userId ?? ""} onChange={(e) => setFilters((f) => ({ ...f, userId: e.target.value ? Number(e.target.value) : undefined }))} />
            <TextField size="small" label="Action" placeholder="upload, delete, write..." value={filters.action ?? ""} onChange={(e) => setFilters((f) => ({ ...f, action: e.target.value || undefined }))} />
            <TextField size="small" type="date" label="From" InputLabelProps={{ shrink: true }} value={filters.from ?? ""} onChange={(e) => setFilters((f) => ({ ...f, from: e.target.value || undefined }))} />
            <TextField size="small" type="date" label="To" InputLabelProps={{ shrink: true }} value={filters.to ?? ""} onChange={(e) => setFilters((f) => ({ ...f, to: e.target.value || undefined }))} />
            <Button size="small" variant="contained" onClick={openAudit}>
              Apply
            </Button>
          </Stack>
          {audit ? (
            <Table size="small">
              <TableHead>
                <TableRow>
                  <TableCell>Time</TableCell>
                  <TableCell>User</TableCell>
                  <TableCell>Action</TableCell>
                  <TableCell>Path</TableCell>
                  <TableCell>Details</TableCell>
                </TableRow>
              </TableHead>
              <TableBody>
                {audit.items.map((row) => (
                  <TableRow key={row.id}>
                    <TableCell>{new Date(row.ts).toLocaleString()}</TableCell>
                    <TableCell>{row.user_id}</TableCell>
                    <TableCell>{row.action}</TableCell>
                    <TableCell>{row.rel_path}</TableCell>
                    <TableCell>
                      <code>{row.details ? JSON.stringify(row.details) : ""}</code>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          ) : (
            <Typography variant="body2" color="text.secondary">
              No data
            </Typography>
          )}
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setAuditOpen(false)}>Close</Button>
        </DialogActions>
      </Dialog>

      <Dialog open={confirmOpen} onClose={handleCancel} maxWidth="xs" fullWidth>
        <DialogTitle>Confirm Action</DialogTitle>
        <DialogContent>
          <Typography>{confirmText}</Typography>
        </DialogContent>
        <DialogActions>
          <Button onClick={handleCancel}>Cancel</Button>
          <Button variant="contained" color="primary" onClick={handleConfirm}>
            Confirm
          </Button>
        </DialogActions>
      </Dialog>
    </Box>
  )
}

export default AdminUsersPage

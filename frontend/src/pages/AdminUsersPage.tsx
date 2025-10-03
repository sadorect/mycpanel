import React, { useEffect, useState } from "react"
import { Box, Typography, Table, TableHead, TableRow, TableCell, TableBody, Alert, Select, MenuItem, FormControl, InputLabel, Stack, Chip, Button } from "@mui/material"
import { getAllUsers } from "../api/auth"
import { listFiles } from "../api/files"

const AdminUsersPage: React.FC = () => {
  const [users, setUsers] = useState<any[]>([])
  const [error, setError] = useState("")
  const [selectedUser, setSelectedUser] = useState<number | "">("")
  const [sample, setSample] = useState<any>(null)

  useEffect(() => {
    const token = localStorage.getItem("token") || ""
    if (!token) { setError("Not authenticated"); return }
    getAllUsers(token).then(r => setUsers(r.data.users)).catch(e => setError(e.response?.data?.message || "Failed to load users"))
  }, [])

  const previewFiles = async () => {
    setSample(null)
    setError("")
    try {
      const token = localStorage.getItem("token") || ""
      const res = await listFiles(token, ".", typeof selectedUser === 'number' ? selectedUser : undefined)
      setSample(res.data)
    } catch (e: any) {
      setError(e.response?.data?.message || "Failed to list files")
    }
  }

  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>Users</Typography>
      {error && <Alert severity="error" sx={{ mb: 2 }}>{error}</Alert>}
      <Table size="small" sx={{ mb: 3 }}>
        <TableHead>
          <TableRow>
            <TableCell>ID</TableCell>
            <TableCell>Username</TableCell>
            <TableCell>Email</TableCell>
            <TableCell>Role</TableCell>
            <TableCell>Status</TableCell>
            <TableCell>Created</TableCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {users.map(u => (
            <TableRow key={u.id}>
              <TableCell>{u.id}</TableCell>
              <TableCell>{u.username}</TableCell>
              <TableCell>{u.email}</TableCell>
              <TableCell>
                <Chip size="small" label={u.role_id === 1 ? 'Admin' : 'User'} color={u.role_id === 1 ? 'primary' : 'default'} />
              </TableCell>
              <TableCell>
                <Chip size="small" label={u.is_active ? 'Active' : 'Inactive'} color={u.is_active ? 'success' : 'default'} variant={u.is_active ? 'filled' : 'outlined'} />
              </TableCell>
              <TableCell>{u.created_at ? new Date(u.created_at).toLocaleString() : '-'}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>

      <Stack direction="row" spacing={2} alignItems="center">
        <FormControl size="small" sx={{ minWidth: 240 }}>
          <InputLabel id="user-select-label">Browse files as</InputLabel>
          <Select labelId="user-select-label" label="Browse files as" value={selectedUser} onChange={(e) => setSelectedUser(e.target.value as any)}>
            <MenuItem value=""><em>None</em></MenuItem>
            {users.map(u => (
              <MenuItem key={u.id} value={u.id}>{u.username} (#{u.id})</MenuItem>
            ))}
          </Select>
        </FormControl>
        <Button variant="contained" onClick={previewFiles} disabled={selectedUser === ""}>Preview root</Button>
      </Stack>

      {sample && (
        <Box sx={{ mt: 2 }}>
          <Typography variant="h6">Root items for user #{String(selectedUser)}</Typography>
          <ul>
            {sample.items.map((it: any) => (
              <li key={it.name}>{it.isDir ? '📁' : '📄'} {it.name}</li>
            ))}
          </ul>
        </Box>
      )}
    </Box>
  )
}

export default AdminUsersPage

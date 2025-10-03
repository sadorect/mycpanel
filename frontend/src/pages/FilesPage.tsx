import React, { useEffect, useMemo, useRef, useState } from "react"
import { Box, Typography, Breadcrumbs, Link as MLink, Button, Table, TableHead, TableRow, TableCell, TableBody, TextField, Alert, Dialog, DialogTitle, DialogContent, DialogActions, Chip, Stack, Select, MenuItem, InputLabel, FormControl, TablePagination, TableSortLabel, Checkbox, FormControlLabel } from "@mui/material"
import { List } from "react-window"
import { listFiles, mkdir, deletePath, uploadFiles, downloadFileUrl, zipUrl, renamePath, bulkDelete, zipMulti } from "../api/files"
import axios from "axios"
import DragAndDrop from "../components/DragAndDrop"
import { getProfile, getAllUsers } from "../api/auth"
import { useNotifications } from "../components/Notifications"

const FilesPage: React.FC = () => {
  const formatDetails = (details: any) => {
    if (!details || typeof details !== "object") return ""
    try {
      const vals = Object.values(details).filter(Boolean) as string[]
      return vals.length ? `: ${vals.join(", ")}` : ""
    } catch {
      return ""
    }
  }
  const [path, setPath] = useState<string>(".")
  const [items, setItems] = useState<Array<{ name: string; isDir: boolean; size: number; mtime: number }>>([])
  const [error, setError] = useState("")
  const [newFolder, setNewFolder] = useState("")
  const [loading, setLoading] = useState(false)
  const [renameOpen, setRenameOpen] = useState(false)
  const [renameFrom, setRenameFrom] = useState("")
  const [renameTo, setRenameTo] = useState("")

  const token = localStorage.getItem("token") || ""
  const [page, setPage] = useState(0)
  const [rowsPerPage, setRowsPerPage] = useState(25)
  const [total, setTotal] = useState(0)
  const [sortBy, setSortBy] = useState<"name" | "size" | "mtime">("name")
  const [sortDir, setSortDir] = useState<"asc" | "desc">("asc")
  const [foldersFirst, setFoldersFirst] = useState(true)
  const [selected, setSelected] = useState<Record<string, boolean>>({})
  const [uploadProgress, setUploadProgress] = useState<number | null>(null)
  const [previewSrc, setPreviewSrc] = useState<string | null>(null)
  const [previewText, setPreviewText] = useState<string | null>(null)
  const [previewType, setPreviewType] = useState<"image" | "pdf" | "text" | null>(null)
  const [editOpen, setEditOpen] = useState(false)
  const [editPath, setEditPath] = useState("")
  const [editContent, setEditContent] = useState("")
  const [isAdmin, setIsAdmin] = useState(false)
  const [targetUserId, setTargetUserId] = useState<number | "">("")
  const [users, setUsers] = useState<any[]>([])
  const { notify } = useNotifications()

  // Virtualized list from react-window

  const load = async (p: string, overrideUserId?: number) => {
    setLoading(true)
    setError("")
    try {
      const uid = typeof overrideUserId === "number" ? overrideUserId : typeof targetUserId === "number" ? targetUserId : undefined
      const res = await listFiles(token, p, uid, { limit: rowsPerPage, offset: page * rowsPerPage, sortBy, sortDir, foldersFirst })
      setItems(res.data.items)
      setTotal(res.data.total || res.data.items?.length || 0)
      setPath(p)
      setSelected({})
    } catch (e: any) {
      setError(e.response?.data?.message || "Failed to load files")
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    const init = async () => {
      const t = localStorage.getItem("token") || ""
      if (t) {
        try {
          const prof = await getProfile(t)
          const p = prof.data || {}
          setIsAdmin(!!(p.role === "admin" || p.role_id === 1 || p.is_admin))
          if (!!(p.role === "admin" || p.role_id === 1 || p.is_admin)) {
            try {
              const r = await getAllUsers(t)
              setUsers(r.data.users || [])
            } catch {}
          }
        } catch {}
      }
      load(".")
    }
    init()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const crumbs = path.split("/").filter(Boolean)
  const crumbPaths = crumbs.map((_, idx) => crumbs.slice(0, idx + 1).join("/"))

  // When pagination or sorting changes, reload current path
  useEffect(() => {
    load(path)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [page, rowsPerPage, sortBy, sortDir, foldersFirst])

  const onUpload = async (ev: React.ChangeEvent<HTMLInputElement>) => {
    const files = ev.target.files
    if (!files) return
    try {
      // manual axios call to capture progress
      const form = new FormData()
      Array.from(files).forEach((f) => form.append("files", f))
      const base = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
      await axios.post(`${base}/files/upload`, form, {
        params: { path, userId: typeof targetUserId === "number" ? targetUserId : undefined },
        headers: { Authorization: `Bearer ${token}` },
        onUploadProgress: (e) => {
          if (e.total) setUploadProgress(Math.round((e.loaded / e.total) * 100))
        },
      })
      setUploadProgress(null)
      notify({ message: "Upload complete", severity: "success" })
      load(path)
    } catch (e: any) {
      setUploadProgress(null)
      const details = e.response?.data?.errors
      const msg = (e.response?.data?.message || e.message || "Upload failed") + formatDetails(details)
      setError(msg)
      notify({ message: msg, severity: "error" })
    }
  }

  const onMkdir = async () => {
    if (!newFolder) return
    const rel = path === "." ? newFolder : `${path}/${newFolder}`
    try {
      await mkdir(token, rel, typeof targetUserId === "number" ? targetUserId : undefined)
      setNewFolder("")
      notify({ message: "Folder created", severity: "success" })
      load(path)
    } catch (e: any) {
      const details = e.response?.data?.errors
      const msg = (e.response?.data?.message || "Failed to create directory") + formatDetails(details)
      setError(msg)
      notify({ message: msg, severity: "error" })
    }
  }

  const enter = (name: string) => {
    const next = path === "." ? name : `${path}/${name}`
    setPage(0)
    load(next)
  }

  const up = () => {
    if (path === ".") return
    const parts = path.split("/").filter(Boolean)
    parts.pop()
    const parent = parts.length ? parts.join("/") : "."
    setPage(0)
    load(parent)
  }
  const toggleSelect = (name: string) => {
    setSelected((prev) => ({ ...prev, [name]: !prev[name] }))
  }

  const allSelected = useMemo(() => items.length > 0 && items.every((it) => selected[it.name]), [items, selected])
  const anySelected = useMemo(() => items.some((it) => selected[it.name]), [items, selected])
  const selectedNames = useMemo(() => items.filter((it) => selected[it.name]).map((it) => it.name), [items, selected])

  const clearSelection = () => setSelected({})

  const doBulkDelete = async () => {
    if (!anySelected) return
    try {
      const rels = selectedNames.map((n) => (path === "." ? n : `${path}/${n}`))
      await bulkDelete(token, rels, typeof targetUserId === "number" ? targetUserId : undefined)
      notify({ message: `Deleted ${rels.length} item(s)`, severity: "success" })
      clearSelection()
      load(path)
    } catch (e: any) {
      const msg = e.response?.data?.message || "Bulk delete failed"
      setError(msg)
      notify({ message: msg, severity: "error" })
    }
  }

  const doZipSelected = async () => {
    if (!anySelected) return
    try {
      const rels = selectedNames.map((n) => (path === "." ? n : `${path}/${n}`))
      const resp = await zipMulti(token, rels, typeof targetUserId === "number" ? targetUserId : undefined)
      const blob = new Blob([resp.data], { type: "application/zip" })
      const url = window.URL.createObjectURL(blob)
      const a = document.createElement("a")
      a.href = url
      a.download = `selection-${new Date().toISOString().replace(/[:.]/g, "-")}.zip`
      a.click()
      window.URL.revokeObjectURL(url)
    } catch (e: any) {
      const msg = e.response?.data?.message || "Zip failed"
      setError(msg)
      notify({ message: msg, severity: "error" })
    }
  }

  const headerCheckbox = (
    <Checkbox
      checked={allSelected}
      indeterminate={!allSelected && anySelected}
      onChange={(e) => {
        const checked = e.target.checked
        if (checked) setSelected(Object.fromEntries(items.map((it) => [it.name, true])))
        else clearSelection()
      }}
    />
  )

  const containerRef = useRef<HTMLDivElement | null>(null)
  const [listHeight, setListHeight] = useState(400)
  const [listWidth, setListWidth] = useState(800)
  useEffect(() => {
    const ro = new ResizeObserver(() => {
      if (!containerRef.current) return
      const rect = containerRef.current.getBoundingClientRect()
      // Leave space for header and pagination
      const available = Math.max(rect.height - 200, 200)
      setListHeight(available)
      setListWidth(Math.max(Math.floor(rect.width), 320))
    })
    if (containerRef.current) ro.observe(containerRef.current)
    return () => ro.disconnect()
  }, [])

  const onDelete = async (name: string) => {
    const target = path === "." ? name : `${path}/${name}`
    try {
      await deletePath(token, target, typeof targetUserId === "number" ? targetUserId : undefined)
      notify({ message: "Deleted", severity: "success" })
      load(path)
    } catch (e: any) {
      const details = e.response?.data?.errors
      const msg = (e.response?.data?.message || "Failed to delete") + formatDetails(details)
      setError(msg)
      notify({ message: msg, severity: "error" })
    }
  }

  const openRename = (name: string) => {
    const from = path === "." ? name : `${path}/${name}`
    setRenameFrom(from)
    setRenameTo(from)
    setRenameOpen(true)
  }

  const doRename = async () => {
    try {
      await renamePath(token, renameFrom, renameTo, typeof targetUserId === "number" ? targetUserId : undefined)
      setRenameOpen(false)
      notify({ message: "Renamed", severity: "success" })
      load(path)
    } catch (e: any) {
      const details = e.response?.data?.errors
      const msg = (e.response?.data?.message || "Failed to rename") + formatDetails(details)
      setError(msg)
      notify({ message: msg, severity: "error" })
    }
  }

  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Files
      </Typography>

      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}
      {uploadProgress !== null && (
        <Alert severity="info" sx={{ mb: 2 }}>
          Uploading… {uploadProgress}%
        </Alert>
      )}

      <Breadcrumbs aria-label="breadcrumb" sx={{ mb: 2 }}>
        <MLink underline="hover" color="inherit" onClick={() => load(".")}>
          root
        </MLink>
        {crumbs.map((c, i) => (
          <MLink key={i} underline="hover" color="inherit" onClick={() => load(crumbPaths[i])}>
            {c}
          </MLink>
        ))}
      </Breadcrumbs>

      <Box display="flex" gap={2} mb={2} alignItems="center">
        <Button variant="outlined" onClick={up}>
          Up
        </Button>
        <Button variant="contained" component="label">
          Upload
          <input type="file" hidden multiple onChange={onUpload} />
        </Button>
        <TextField size="small" placeholder="New folder name" value={newFolder} onChange={(e) => setNewFolder(e.target.value)} />
        <Button variant="outlined" onClick={onMkdir}>
          Create Folder
        </Button>
        {isAdmin && (
          <FormControl size="small" sx={{ minWidth: 220 }}>
            <InputLabel id="user-select-label">Browse as user</InputLabel>
            <Select
              labelId="user-select-label"
              label="Browse as user"
              value={targetUserId}
              onChange={(e) => {
                const val = e.target.value as any
                setTargetUserId(val)
                load(path, typeof val === "number" ? val : undefined)
              }}
            >
              <MenuItem value="">
                <em>Self</em>
              </MenuItem>
              {users.map((u) => (
                <MenuItem key={u.id} value={u.id}>
                  {u.username} (#{u.id})
                </MenuItem>
              ))}
            </Select>
          </FormControl>
        )}
        <FormControlLabel control={<Checkbox checked={foldersFirst} onChange={(e) => setFoldersFirst(e.target.checked)} />} label="Folders first" />
        {anySelected && (
          <Stack direction="row" spacing={1} alignItems="center">
            <Chip size="small" label={`${selectedNames.length} selected`} />
            <Button size="small" color="error" onClick={doBulkDelete}>
              Delete selected
            </Button>
            <Button size="small" onClick={doZipSelected}>
              Zip selected
            </Button>
            <Button size="small" onClick={clearSelection}>
              Clear
            </Button>
          </Stack>
        )}
      </Box>

      <Box mb={2}>
        <DragAndDrop
          onFiles={async (files) => {
            try {
              const form = new FormData()
              files.forEach((f) => form.append("files", f))
              const base = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
              await axios.post(`${base}/files/upload`, form, {
                params: { path, userId: typeof targetUserId === "number" ? targetUserId : undefined },
                headers: { Authorization: `Bearer ${token}` },
                onUploadProgress: (e) => {
                  if (e.total) setUploadProgress(Math.round((e.loaded / e.total) * 100))
                },
              })
              setUploadProgress(null)
              notify({ message: "Upload complete", severity: "success" })
              load(path)
            } catch (err: any) {
              setUploadProgress(null)
              const details = err.response?.data?.errors
              const msg = (err.response?.data?.message || err.message || "Upload failed") + formatDetails(details)
              setError(msg)
              notify({ message: msg, severity: "error" })
            }
          }}
        />
      </Box>

      <Box ref={containerRef} sx={{ minHeight: 400 }}>
        <Table size="small">
          <TableHead>
            <TableRow>
              <TableCell padding="checkbox">{headerCheckbox}</TableCell>
              <TableCell sortDirection={sortBy === "name" ? sortDir : false}>
                <TableSortLabel
                  active={sortBy === "name"}
                  direction={sortBy === "name" ? sortDir : "asc"}
                  onClick={() => {
                    setSortBy("name")
                    setSortDir(sortBy === "name" && sortDir === "asc" ? "desc" : "asc")
                  }}
                >
                  Name
                </TableSortLabel>
              </TableCell>
              <TableCell>Type</TableCell>
              <TableCell align="right" sortDirection={sortBy === "size" ? sortDir : false}>
                <TableSortLabel
                  active={sortBy === "size"}
                  direction={sortBy === "size" ? sortDir : "asc"}
                  onClick={() => {
                    setSortBy("size")
                    setSortDir(sortBy === "size" && sortDir === "asc" ? "desc" : "asc")
                  }}
                >
                  Size
                </TableSortLabel>
              </TableCell>
              <TableCell sortDirection={sortBy === "mtime" ? sortDir : false}>
                <TableSortLabel
                  active={sortBy === "mtime"}
                  direction={sortBy === "mtime" ? sortDir : "asc"}
                  onClick={() => {
                    setSortBy("mtime")
                    setSortDir(sortBy === "mtime" && sortDir === "asc" ? "desc" : "asc")
                  }}
                >
                  Modified
                </TableSortLabel>
              </TableCell>
              <TableCell align="right">Actions</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            <List height={listHeight} itemCount={items.length} itemSize={48} width={listWidth} ariaAttributes={{}} itemKey={(index: number) => items[index]?.name || index}>
              {({ index, style }: any) => {
                const it = items[index]
                if (!it) return null
                return (
                  <TableRow hover style={style} key={it.name}>
                    <TableCell padding="checkbox">
                      <Checkbox checked={!!selected[it.name]} onChange={() => toggleSelect(it.name)} />
                    </TableCell>
                    <TableCell>{it.name}</TableCell>
                    <TableCell>{it.isDir ? "Folder" : "File"}</TableCell>
                    <TableCell align="right">{it.isDir ? "-" : it.size}</TableCell>
                    <TableCell>{new Date(it.mtime).toLocaleString()}</TableCell>
                    <TableCell align="right">
                      {it.isDir ? (
                        <Button size="small" onClick={() => enter(it.name)}>
                          Open
                        </Button>
                      ) : (
                        <Button size="small" href={downloadFileUrl(path === "." ? it.name : `${path}/${it.name}`, typeof targetUserId === "number" ? targetUserId : undefined)}>
                          Download
                        </Button>
                      )}
                      {!it.isDir && (
                        <Button
                          size="small"
                          onClick={async () => {
                            const rel = path === "." ? it.name : `${path}/${it.name}`
                            const lower = it.name.toLowerCase()
                            if (/(\.png|\.jpg|\.jpeg|\.gif|\.webp|\.svg)$/.test(lower)) {
                              const token = localStorage.getItem("token") || ""
                              const base = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
                              const url = `${base}/files/raw?path=${encodeURIComponent(rel)}${token ? `&token=${encodeURIComponent(token)}` : ""}`
                              setPreviewText(null)
                              setPreviewSrc(url)
                              setPreviewType("image")
                            } else if (/\.pdf$/.test(lower)) {
                              const token = localStorage.getItem("token") || ""
                              const base = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
                              const url = `${base}/files/raw?path=${encodeURIComponent(rel)}${token ? `&token=${encodeURIComponent(token)}` : ""}`
                              setPreviewText(null)
                              setPreviewSrc(url)
                              setPreviewType("pdf")
                            } else if (/(\.txt|\.md|\.log|\.json|\.js|\.ts|\.css|\.html|\.py|\.sh|\.yml|\.yaml|\.ini|\.conf|\.env)$/.test(lower)) {
                              try {
                                setPreviewSrc(null)
                                const base = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
                                const res = await axios.get(`${base}/files/text`, { params: { path: rel, userId: typeof targetUserId === "number" ? targetUserId : undefined }, headers: { Authorization: `Bearer ${token}` } })
                                setPreviewText(res.data.content)
                                setPreviewType("text")
                                setEditPath(rel)
                                setEditContent(res.data.content)
                              } catch (err: any) {
                                setError(err.response?.data?.message || "Preview failed")
                              }
                            } else {
                              setError("Preview not supported for this file type")
                            }
                          }}
                        >
                          Preview
                        </Button>
                      )}
                      <Button size="small" href={zipUrl(path === "." ? it.name : `${path}/${it.name}`, typeof targetUserId === "number" ? targetUserId : undefined)}>
                        Zip
                      </Button>
                      <Button size="small" onClick={() => openRename(it.name)}>
                        Rename
                      </Button>
                      <Button size="small" color="error" onClick={() => onDelete(it.name)}>
                        Delete
                      </Button>
                    </TableCell>
                  </TableRow>
                )
              }}
            </List>
          </TableBody>
        </Table>
      </Box>

      <TablePagination
        component="div"
        count={total}
        page={page}
        onPageChange={(_, newPage) => setPage(newPage)}
        rowsPerPage={rowsPerPage}
        onRowsPerPageChange={(e) => {
          const val = parseInt(e.target.value, 10)
          setRowsPerPage(val)
          setPage(0)
        }}
        rowsPerPageOptions={[10, 25, 50, 100]}
      />

      {(previewSrc || previewText) && (
        <Box mt={2}>
          <Box display="flex" alignItems="center" justifyContent="space-between" mb={1}>
            <Typography variant="h6">Preview</Typography>
            <Button
              size="small"
              onClick={() => {
                setPreviewSrc(null)
                setPreviewText(null)
                setPreviewType(null)
              }}
            >
              Close
            </Button>
          </Box>
          {previewType === "image" && previewSrc && (
            <Box sx={{ border: "1px solid #ddd", p: 1 }}>
              {/* eslint-disable-next-line jsx-a11y/alt-text */}
              <img src={previewSrc} style={{ maxWidth: "100%" }} />
            </Box>
          )}
          {previewType === "pdf" && previewSrc && (
            <Box sx={{ border: "1px solid #ddd", height: 600 }}>
              <iframe src={previewSrc} title="PDF Preview" style={{ width: "100%", height: "100%", border: 0 }} />
            </Box>
          )}
          {previewType === "text" && previewText && (
            <Box sx={{ border: "1px solid #ddd", p: 1, whiteSpace: "pre-wrap", maxHeight: 600, overflow: "auto" }}>
              {previewText}
              <Box mt={2}>
                <Button size="small" variant="outlined" onClick={() => setEditOpen(true)}>
                  Edit
                </Button>
              </Box>
            </Box>
          )}
        </Box>
      )}

      <Dialog open={editOpen} onClose={() => setEditOpen(false)} maxWidth="md" fullWidth>
        <DialogTitle>Edit file</DialogTitle>
        <DialogContent>
          <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
            {editPath}
          </Typography>
          <TextField multiline fullWidth minRows={12} value={editContent} onChange={(e) => setEditContent(e.target.value)} />
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setEditOpen(false)}>Cancel</Button>
          <Button
            variant="contained"
            onClick={async () => {
              try {
                const base = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
                await axios.post(`${base}/files/write`, { path: editPath, content: editContent, backup: true, userId: typeof targetUserId === "number" ? targetUserId : undefined }, { headers: { Authorization: `Bearer ${token}` } })
                setEditOpen(false)
                setPreviewText(editContent)
                notify({ message: "Saved", severity: "success" })
                load(path)
              } catch (err: any) {
                const msg = err.response?.data?.message || "Save failed"
                setError(msg)
                notify({ message: msg, severity: "error" })
              }
            }}
          >
            Save
          </Button>
        </DialogActions>
      </Dialog>

      <Dialog open={renameOpen} onClose={() => setRenameOpen(false)}>
        <DialogTitle>Rename</DialogTitle>
        <DialogContent>
          <TextField fullWidth label="New path" value={renameTo} onChange={(e) => setRenameTo(e.target.value)} />
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setRenameOpen(false)}>Cancel</Button>
          <Button variant="contained" onClick={doRename}>
            Rename
          </Button>
        </DialogActions>
      </Dialog>
    </Box>
  )
}

export default FilesPage

import React, { useEffect, useMemo, useRef, useState } from "react"
import { Box, Typography, Breadcrumbs, Link as MLink, Button, Table, TableHead, TableRow, TableCell, TableBody, TextField, Alert, Dialog, DialogTitle, DialogContent, DialogActions, Chip, Stack, Select, MenuItem, InputLabel, FormControl, TablePagination, TableSortLabel, Checkbox, FormControlLabel, Tooltip, Menu } from "@mui/material"
import { List } from "react-window"
import { listFiles, mkdir, deletePath, uploadFiles, downloadFileUrl, zipUrl, renamePath, bulkDelete, zipMulti, writeFile, zipSave } from "../api/files"
import axios from "axios"
import ReactMarkdown from "react-markdown"
import FolderIcon from "@mui/icons-material/Folder"
import InsertDriveFileIcon from "@mui/icons-material/InsertDriveFile"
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
  const [previewOpen, setPreviewOpen] = useState(false)
  const [previewPath, setPreviewPath] = useState("")
  const [editOpen, setEditOpen] = useState(false)
  const [editPath, setEditPath] = useState("")
  const [editContent, setEditContent] = useState("")
  const [editBackup, setEditBackup] = useState(true)
  const [saving, setSaving] = useState(false)
  const [isAdmin, setIsAdmin] = useState(false)
  const [targetUserId, setTargetUserId] = useState<number | "">("")
  const [users, setUsers] = useState<any[]>([])
  const [userFilter, setUserFilter] = useState("")
  const { notify } = useNotifications()

  const load = async (p: string, overrideUserId?: number) => {
    setLoading(true)
    setError("")
    try {
      const uid = typeof overrideUserId === "number" ? overrideUserId : typeof targetUserId === "number" ? targetUserId : undefined
      const res = await listFiles(token, p, uid, {
        limit: rowsPerPage,
        offset: page * rowsPerPage,
        sortBy,
        sortDir,
        foldersFirst,
      })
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
  const filteredUsers = useMemo(() => {
    const q = userFilter.trim().toLowerCase()
    if (!q) return users
    return users.filter((u) => {
      const s = `${u.email || ""} ${u.username || ""} ${u.name || ""}`.toLowerCase()
      return s.includes(q)
    })
  }, [users, userFilter])

  const formatBytes = (bytes: number) => {
    if (!bytes || bytes < 0) return "-"
    const units = ["B", "KB", "MB", "GB", "TB"]
    let i = 0
    let val = bytes
    while (val >= 1024 && i < units.length - 1) {
      val /= 1024
      i++
    }
    const fixed = val >= 100 ? val.toFixed(0) : val >= 10 ? val.toFixed(1) : val.toFixed(2)
    return `${fixed} ${units[i]}`
  }

  useEffect(() => {
    load(path)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [page, rowsPerPage, sortBy, sortDir, foldersFirst])

  const toggleSelect = (name: string) => {
    setSelected((prev) => ({ ...prev, [name]: !prev[name] }))
  }

  const allSelected = useMemo(() => items.length > 0 && items.every((it) => selected[it.name]), [items, selected])
  const anySelected = useMemo(() => items.some((it) => selected[it.name]), [items, selected])
  const selectedNames = useMemo(() => items.filter((it) => selected[it.name]).map((it) => it.name), [items, selected])

  const clearSelection = () => setSelected({})

  const containerRef = useRef<HTMLDivElement | null>(null)
  const [listHeight, setListHeight] = useState(400)
  const [listWidth, setListWidth] = useState(800)
  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const uploadAbortRef = useRef<AbortController | null>(null)
  const [bulkConfirmOpen, setBulkConfirmOpen] = useState(false)
  const [imageZoom, setImageZoom] = useState(false)
  const [originalContent, setOriginalContent] = useState<string | null>(null)
  const [lastSavedAt, setLastSavedAt] = useState<string | null>(null)
  const [ctxMenu, setCtxMenu] = useState<null | { mouseX: number; mouseY: number; item: any }>(null)
  const [zipDialogOpen, setZipDialogOpen] = useState(false)
  const [zipMode, setZipMode] = useState<"single" | "multi">("single")
  const [zipTarget, setZipTarget] = useState<any | null>(null)
  const [zipDest, setZipDest] = useState("")
  const [zipping, setZipping] = useState(false)

  useEffect(() => {
    const ro = new ResizeObserver(() => {
      if (!containerRef.current) return
      const rect = containerRef.current.getBoundingClientRect()
      const available = Math.max(rect.height - 200, 200)
      setListHeight(available)
      setListWidth(Math.max(Math.floor(rect.width), 320))
    })
    if (containerRef.current) ro.observe(containerRef.current)
    return () => ro.disconnect()
  }, [])

  const handleUpload = async (files: File[]) => {
    if (!files || files.length === 0) return
    setError("")
    setUploadProgress(0)
    try {
      uploadAbortRef.current = new AbortController()
      await uploadFiles(token, path, files, typeof targetUserId === "number" ? targetUserId : undefined, (pct) => setUploadProgress(pct), uploadAbortRef.current.signal)
      notify({ message: `Uploaded ${files.length} file${files.length > 1 ? "s" : ""}`, severity: "success" })
      load(path)
    } catch (e: any) {
      if ((axios as any).isCancel?.(e) || e?.code === "ERR_CANCELED" || e?.message === "canceled") {
        notify({ message: "Upload canceled", severity: "info" })
      } else {
        setError(e.response?.data?.message || "Upload failed")
      }
    } finally {
      setUploadProgress(null)
      if (fileInputRef.current) fileInputRef.current.value = ""
      uploadAbortRef.current = null
    }
  }

  const handleCreateFolder = async () => {
    const name = newFolder.trim()
    if (!name) return
    try {
      const rel = path === "." ? name : `${path}/${name}`
      await mkdir(token, rel, typeof targetUserId === "number" ? targetUserId : undefined)
      setNewFolder("")
      notify({ message: "Folder created", severity: "success" })
      load(path)
    } catch (e: any) {
      setError(e.response?.data?.message || "Failed to create folder")
    }
  }

  const handleBulkDelete = async () => {
    if (!selectedNames.length) return
    setBulkConfirmOpen(true)
  }

  const confirmBulkDelete = async () => {
    try {
      const paths = selectedNames.map((n) => (path === "." ? n : `${path}/${n}`))
      await bulkDelete(token, paths, typeof targetUserId === "number" ? targetUserId : undefined)
      clearSelection()
      notify({ message: "Deleted selected items", severity: "success" })
      load(path)
    } catch (e: any) {
      setError(e.response?.data?.message || "Bulk delete failed")
    } finally {
      setBulkConfirmOpen(false)
    }
  }

  const handleZipSelected = async () => {
    if (!selectedNames.length) return
    try {
      const paths = selectedNames.map((n) => (path === "." ? n : `${path}/${n}`))
      const res = await zipMulti(token, paths, typeof targetUserId === "number" ? targetUserId : undefined)
      const blob = new Blob([res.data], { type: "application/zip" })
      const url = URL.createObjectURL(blob)
      const a = document.createElement("a")
      a.href = url
      a.download = "selected.zip"
      document.body.appendChild(a)
      a.click()
      a.remove()
      URL.revokeObjectURL(url)
    } catch (e: any) {
      setError(e.response?.data?.message || "Zip failed")
    }
  }

  const openPreviewFor = async (it: any) => {
    const rel = path === "." ? it.name : `${path}/${it.name}`
    const lower = it.name.toLowerCase()
    const token = localStorage.getItem("token") || ""
    const base = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
    if (/\.(png|jpg|jpeg|gif|webp|svg)$/.test(lower)) {
      setPreviewText(null)
      setPreviewSrc(`${base}/files/raw?path=${encodeURIComponent(rel)}${token ? `&token=${encodeURIComponent(token)}` : ""}`)
      setPreviewType("image")
      setPreviewPath(rel)
      setPreviewOpen(true)
      setImageZoom(false)
    } else if (/\.pdf$/.test(lower)) {
      setPreviewText(null)
      setPreviewSrc(`${base}/files/raw?path=${encodeURIComponent(rel)}${token ? `&token=${encodeURIComponent(token)}` : ""}`)
      setPreviewType("pdf")
      setPreviewPath(rel)
      setPreviewOpen(true)
      setImageZoom(false)
    } else if (/\.(txt|md|log|json|js|ts|css|html|py|sh|yml|yaml|ini|conf|env)$/.test(lower)) {
      try {
        setPreviewSrc(null)
        const res = await axios.get(`${base}/files/text`, {
          params: { path: rel, userId: typeof targetUserId === "number" ? targetUserId : undefined },
          headers: { Authorization: `Bearer ${token}` },
        })
        setPreviewText(res.data.content)
        setPreviewType("text")
        setEditPath(rel)
        setEditContent(res.data.content)
        setOriginalContent(res.data.content)
        setPreviewPath(rel)
        setPreviewOpen(true)
      } catch (err: any) {
        setError(err.response?.data?.message || "Preview failed")
      }
    } else {
      setError("Preview not supported for this file type")
    }
  }

  const runActionFor = async (it: any, action: string) => {
    const rel = path === "." ? it.name : `${path}/${it.name}`
    try {
      switch (action) {
        case "open":
          if (it.isDir) await load(rel)
          break
        case "download": {
          const href = downloadFileUrl(rel, typeof targetUserId === "number" ? targetUserId : undefined)
          window.location.href = href
          break
        }
        case "preview":
          await openPreviewFor(it)
          break
        case "zip": {
          const href = zipUrl(rel, typeof targetUserId === "number" ? targetUserId : undefined)
          window.location.href = href
          break
        }
        case "rename": {
          const baseName = it.name
          const input = window.prompt("Rename to:", baseName)
          if (!input || input === baseName) return
          const from = rel
          const to = path === "." ? input : `${path}/${input}`
          await renamePath(token, from, to, typeof targetUserId === "number" ? targetUserId : undefined)
          notify({ message: "Renamed", severity: "success" })
          await load(path)
          break
        }
        case "delete":
          await deletePath(token, rel, typeof targetUserId === "number" ? targetUserId : undefined)
          notify({ message: "Deleted", severity: "success" })
          await load(path)
          break
        default:
          break
      }
    } catch (e: any) {
      setError(e.response?.data?.message || "Action failed")
    }
  }

  const renderActions = (it: any) => {
    return (
      <FormControl size="small">
        <Select
          value=""
          displayEmpty
          renderValue={() => "Actions"}
          onChange={(e) => {
            const action = e.target.value as string
            if (action === "zip") {
              setZipMode("single")
              setZipTarget(it)
              const base = it.isDir ? it.name : it.name.replace(/\.[^.]+$/, "")
              setZipDest(`${base}.zip`)
              setZipDialogOpen(true)
            } else {
              runActionFor(it, action)
            }
          }}
          sx={{ minWidth: 140 }}
        >
          <MenuItem value="open" disabled={!it.isDir}>
            Open
          </MenuItem>
          <MenuItem value="download" disabled={it.isDir}>
            Download
          </MenuItem>
          <MenuItem value="preview" disabled={it.isDir}>
            Preview
          </MenuItem>
          <MenuItem value="zip">Zip</MenuItem>
          <MenuItem value="rename">Rename</MenuItem>
          <MenuItem value="delete" sx={{ color: "error.main" }}>
            Delete
          </MenuItem>
        </Select>
      </FormControl>
    )
  }

  const renderRow = (it: any, style: React.CSSProperties = {}) => {
    if (!it) return null
    return (
      <TableRow
        hover
        style={style}
        key={it.name}
        onContextMenu={(e) => {
          e.preventDefault()
          setCtxMenu(ctxMenu && ctxMenu.item?.name === it.name ? null : { mouseX: e.clientX - 2, mouseY: e.clientY - 4, item: it })
        }}
      >
        <TableCell padding="checkbox">
          <Checkbox checked={!!selected[it.name]} onChange={() => toggleSelect(it.name)} />
        </TableCell>
        <TableCell>
          <Stack direction="row" spacing={1} alignItems="center">
            {it.isDir ? <FolderIcon fontSize="small" /> : <InsertDriveFileIcon fontSize="small" />}
            <Tooltip title={path === "." ? it.name : `${path}/${it.name}`}>
              <span>{it.name}</span>
            </Tooltip>
          </Stack>
        </TableCell>
        <TableCell>{it.isDir ? "Folder" : "File"}</TableCell>
        <TableCell align="right">
          {it.isDir ? (
            "-"
          ) : (
            <Tooltip title={`${it.size} bytes`}>
              <span>{formatBytes(it.size)}</span>
            </Tooltip>
          )}
        </TableCell>
        <TableCell>
          <Tooltip title={new Date(it.mtime).toISOString()}>
            <span>{new Date(it.mtime).toLocaleString()}</span>
          </Tooltip>
        </TableCell>
        <TableCell align="right">{renderActions(it)}</TableCell>
      </TableRow>
    )
  }

  const renderRows = () => {
    const canVirtualize = items.length > 200 && listWidth >= 320 && listHeight >= 200
    if (canVirtualize) {
      return (
        <List
          height={listHeight}
          itemCount={items.length}
          itemSize={48}
          width={listWidth}
          outerElementType={React.forwardRef<HTMLTableSectionElement>((props, ref) => (
            <tbody {...props} ref={ref as any} />
          ))}
          itemKey={(index: number) => items[index]?.name || index}
        >
          {({ index, style }: any) => renderRow(items[index], style)}
        </List>
      )
    } else {
      return items.map((it) => renderRow(it))
    }
  }

  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Files
      </Typography>

      {/* Controls bar: filters and options */}
      <Stack direction={{ xs: "column", md: "row" }} spacing={2} alignItems={{ xs: "stretch", md: "center" }} sx={{ mb: 1 }}>
        {isAdmin && (
          <FormControl size="small" sx={{ minWidth: 240 }}>
            <InputLabel id="view-as-user-label">View as user</InputLabel>
            <Select
              labelId="view-as-user-label"
              label="View as user"
              value={typeof targetUserId === "number" ? targetUserId : ""}
              onChange={(e) => {
                const val = e.target.value as any
                const uid = val === "" ? "" : Number(val)
                setTargetUserId(uid)
                setPage(0)
                setPath(".")
                if (val === "") load(".")
                else load(".", Number(val))
              }}
            >
              <MenuItem value="">Me</MenuItem>
              {filteredUsers.map((u) => (
                <MenuItem key={u.id ?? u.user_id} value={u.id ?? u.user_id}>
                  {u.email || u.username || u.name || `User #${u.id ?? u.user_id}`}
                </MenuItem>
              ))}
            </Select>
          </FormControl>
        )}
        {isAdmin && <TextField size="small" placeholder="Filter users" value={userFilter} onChange={(e) => setUserFilter(e.target.value)} sx={{ minWidth: 200 }} />}
        <FormControlLabel control={<Checkbox checked={foldersFirst} onChange={(e) => setFoldersFirst(e.target.checked)} />} label="Folders first" />
      </Stack>

      {/* Actions bar: bulk and file operations */}
      <Box sx={{ mb: 2, p: 1, border: (theme) => `1px solid ${theme.palette.divider}`, borderRadius: 1 }}>
        <Stack direction={{ xs: "column", md: "row" }} spacing={1} alignItems={{ xs: "stretch", md: "center" }} justifyContent="space-between">
          <Stack direction="row" spacing={1} flexWrap="wrap">
            <Button size="small" disabled={items.length === 0 || allSelected} onClick={() => setSelected(Object.fromEntries(items.map((it) => [it.name, true])))}>
              Select all on page
            </Button>
            <Button size="small" disabled={!anySelected} onClick={clearSelection}>
              Clear selection
            </Button>
            <Button size="small" color="error" disabled={!anySelected} onClick={handleBulkDelete}>
              Delete selected
            </Button>
            <Button
              size="small"
              disabled={!anySelected}
              onClick={() => {
                setZipMode("multi")
                setZipTarget({ names: selectedNames })
                setZipDest("selection.zip")
                setZipDialogOpen(true)
              }}
            >
              Zip selected
            </Button>
          </Stack>
          <Stack direction="row" spacing={1} flexWrap="wrap" sx={{ alignItems: "center" }}>
            <TextField
              size="small"
              label="New folder"
              value={newFolder}
              onChange={(e) => setNewFolder(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") handleCreateFolder()
              }}
            />
            <Button size="small" variant="outlined" onClick={handleCreateFolder} disabled={!newFolder.trim()}>
              Create
            </Button>
            <Button size="small" variant="contained" component="label" disabled={uploadProgress !== null}>
              Select files
              <input
                ref={fileInputRef}
                type="file"
                multiple
                hidden
                onChange={(e) => {
                  const files = e.target.files ? Array.from(e.target.files) : []
                  if (files.length) handleUpload(files)
                }}
              />
            </Button>
          </Stack>
        </Stack>
      </Box>

      {/* Context menu for row actions */}
      <Menu open={!!ctxMenu} onClose={() => setCtxMenu(null)} anchorReference="anchorPosition" anchorPosition={ctxMenu ? { top: ctxMenu.mouseY, left: ctxMenu.mouseX } : undefined}>
        {ctxMenu && (
          <>
            <MenuItem
              disabled={!ctxMenu.item.isDir}
              onClick={async () => {
                await runActionFor(ctxMenu.item, "open")
                setCtxMenu(null)
              }}
            >
              Open
            </MenuItem>
            <MenuItem
              disabled={ctxMenu.item.isDir}
              onClick={async () => {
                await runActionFor(ctxMenu.item, "download")
                setCtxMenu(null)
              }}
            >
              Download
            </MenuItem>
            <MenuItem
              disabled={ctxMenu.item.isDir}
              onClick={async () => {
                await runActionFor(ctxMenu.item, "preview")
                setCtxMenu(null)
              }}
            >
              Preview
            </MenuItem>
            <MenuItem
              onClick={() => {
                setZipMode("single")
                setZipTarget(ctxMenu.item)
                const base = ctxMenu.item.isDir ? ctxMenu.item.name : ctxMenu.item.name.replace(/\.[^.]+$/, "")
                setZipDest(`${base}.zip`)
                setCtxMenu(null)
                setZipDialogOpen(true)
              }}
            >
              Zip
            </MenuItem>
            <MenuItem
              onClick={async () => {
                await runActionFor(ctxMenu.item, "rename")
                setCtxMenu(null)
              }}
            >
              Rename
            </MenuItem>
            <MenuItem
              sx={{ color: "error.main" }}
              onClick={async () => {
                await runActionFor(ctxMenu.item, "delete")
                setCtxMenu(null)
              }}
            >
              Delete
            </MenuItem>
          </>
        )}
      </Menu>

      {/* Zip option dialog */}
      <Dialog open={zipDialogOpen} onClose={() => !zipping && setZipDialogOpen(false)} maxWidth="sm" fullWidth>
        <DialogTitle>Zip options</DialogTitle>
        <DialogContent dividers>
          <Typography sx={{ mb: 2 }}>Choose what to do with the zipped output.</Typography>
          <Stack spacing={2}>
            <TextField label="Destination filename (for Save)" helperText="This will be created in the current folder if you choose Save" value={zipDest} onChange={(e) => setZipDest(e.target.value)} placeholder="archive.zip" fullWidth />
          </Stack>
        </DialogContent>
        <DialogActions>
          <Button disabled={zipping} onClick={() => setZipDialogOpen(false)}>
            Cancel
          </Button>
          <Button
            disabled={zipping}
            onClick={async () => {
              // Download flow
              try {
                setZipping(true)
                if (zipMode === "single" && zipTarget) {
                  const rel = path === "." ? zipTarget.name : `${path}/${zipTarget.name}`
                  const href = zipUrl(rel, typeof targetUserId === "number" ? targetUserId : undefined)
                  window.location.href = href
                } else if (zipMode === "multi") {
                  const paths = selectedNames.map((n) => (path === "." ? n : `${path}/${n}`))
                  const res = await zipMulti(token, paths, typeof targetUserId === "number" ? targetUserId : undefined)
                  const blob = new Blob([res.data], { type: "application/zip" })
                  const url = URL.createObjectURL(blob)
                  const a = document.createElement("a")
                  a.href = url
                  a.download = zipDest || "selection.zip"
                  document.body.appendChild(a)
                  a.click()
                  a.remove()
                  URL.revokeObjectURL(url)
                }
                setZipDialogOpen(false)
              } catch (e: any) {
                setError(e.response?.data?.message || "Zip download failed")
              } finally {
                setZipping(false)
              }
            }}
          >
            Download
          </Button>
          <Button
            variant="contained"
            disabled={zipping || !zipDest.trim()}
            onClick={async () => {
              // Save flow
              try {
                setZipping(true)
                const destPath = path === "." ? zipDest.trim() : `${path}/${zipDest.trim()}`
                if (zipMode === "single" && zipTarget) {
                  const rel = path === "." ? zipTarget.name : `${path}/${zipTarget.name}`
                  await zipSave(token, destPath, { path: rel, userId: typeof targetUserId === "number" ? targetUserId : undefined })
                } else if (zipMode === "multi") {
                  const paths = selectedNames.map((n) => (path === "." ? n : `${path}/${n}`))
                  await zipSave(token, destPath, { paths, userId: typeof targetUserId === "number" ? targetUserId : undefined })
                }
                notify({ message: "Zip saved", severity: "success" })
                setZipDialogOpen(false)
                load(path)
              } catch (e: any) {
                setError(e.response?.data?.message || "Zip save failed")
              } finally {
                setZipping(false)
              }
            }}
          >
            Save
          </Button>
        </DialogActions>
      </Dialog>

      {/* Drag-and-drop upload */}
      <Box sx={{ mb: 2 }}>
        <DragAndDrop onFiles={handleUpload} />
      </Box>

      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error}
        </Alert>
      )}
      {uploadProgress !== null && (
        <Alert severity="info" sx={{ mb: 2, display: "flex", alignItems: "center", justifyContent: "space-between" }}>
          <span>Uploading… {uploadProgress}%</span>
          <Button size="small" color="inherit" onClick={() => uploadAbortRef.current?.abort()}>
            Cancel upload
          </Button>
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

      <Box ref={containerRef} sx={{ minHeight: 400 }}>
        <Table size="small">
          <TableHead>
            <TableRow>
              <TableCell padding="checkbox">
                <Checkbox
                  checked={allSelected}
                  indeterminate={!allSelected && anySelected}
                  onChange={(e) => {
                    const checked = e.target.checked
                    if (checked) setSelected(Object.fromEntries(items.map((it) => [it.name, true])))
                    else clearSelection()
                  }}
                />
              </TableCell>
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
          {items.length > 200 && listWidth >= 320 && listHeight >= 200 ? (
            // Render virtualized rows directly; List above renders a <tbody> as outer element
            renderRows()
          ) : (
            <TableBody>{renderRows()}</TableBody>
          )}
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

      {/* Preview Modal */}
      <Dialog
        open={previewOpen}
        onClose={() => {
          setPreviewOpen(false)
          setPreviewSrc(null)
          setPreviewText(null)
          setPreviewType(null)
          setPreviewPath("")
          setImageZoom(false)
        }}
        maxWidth="lg"
        fullWidth
      >
        <DialogTitle>Preview{previewPath ? ` — ${previewPath}` : ""}</DialogTitle>
        <DialogContent dividers>
          {previewType === "image" && previewSrc && (
            <Box sx={{ border: "1px solid #ddd", p: 1, overflow: "auto" }}>
              {/* eslint-disable-next-line jsx-a11y/alt-text */}
              <img
                src={previewSrc}
                onClick={() => setImageZoom((z) => !z)}
                style={{
                  cursor: imageZoom ? "zoom-out" : "zoom-in",
                  transform: imageZoom ? "scale(1.8)" : "scale(1)",
                  transformOrigin: "top left",
                  transition: "transform 0.2s ease",
                  maxWidth: imageZoom ? "unset" : "100%",
                  maxHeight: imageZoom ? "unset" : "80vh",
                  display: "block",
                }}
              />
            </Box>
          )}
          {previewType === "pdf" && previewSrc && (
            <Box sx={{ border: "1px solid #ddd", height: "80vh" }}>
              <iframe src={previewSrc} title="PDF Preview" style={{ width: "100%", height: "100%", border: 0 }} />
            </Box>
          )}
          {previewType === "text" && previewText && (
            <Box sx={{ border: "1px solid #ddd", p: 1, maxHeight: "70vh", overflow: "auto" }}>
              {/\.md$/i.test(previewPath) ? (
                <ReactMarkdown>{previewText}</ReactMarkdown>
              ) : (
                <pre style={{ margin: 0, whiteSpace: "pre" }}>
                  <code>{previewText}</code>
                </pre>
              )}
            </Box>
          )}
        </DialogContent>
        <DialogActions>
          {(previewType === "image" || previewType === "pdf") && previewSrc && <Button onClick={() => window.open(previewSrc!, "_blank")}>Open in new tab</Button>}
          {previewType === "text" && (
            <Button
              onClick={() => {
                setEditOpen(true)
              }}
            >
              Edit
            </Button>
          )}
          <Button
            variant="contained"
            onClick={() => {
              setPreviewOpen(false)
              setPreviewSrc(null)
              setPreviewText(null)
              setPreviewType(null)
              setPreviewPath("")
              setImageZoom(false)
            }}
          >
            Close
          </Button>
        </DialogActions>
      </Dialog>

      {/* Bulk delete confirmation */}
      <Dialog open={bulkConfirmOpen} onClose={() => setBulkConfirmOpen(false)}>
        <DialogTitle>Delete selected</DialogTitle>
        <DialogContent dividers>
          <Typography>Are you sure you want to delete {selectedNames.length} selected item(s)?</Typography>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setBulkConfirmOpen(false)}>Cancel</Button>
          <Button color="error" variant="contained" onClick={confirmBulkDelete}>
            Delete
          </Button>
        </DialogActions>
      </Dialog>

      {/* Edit Text Modal */}
      <Dialog
        open={editOpen}
        onClose={() => {
          if (originalContent !== null && editContent !== originalContent) {
            const ok = window.confirm("Discard unsaved changes?")
            if (!ok) return
          }
          setEditOpen(false)
        }}
        maxWidth="md"
        fullWidth
      >
        <DialogTitle>
          Edit file — {editPath}
          {lastSavedAt && (
            <Typography component="span" variant="caption" sx={{ ml: 1, color: "text.secondary" }}>
              (Last saved: {lastSavedAt})
            </Typography>
          )}
        </DialogTitle>
        <DialogContent dividers>
          <TextField multiline minRows={12} fullWidth value={editContent} onChange={(e) => setEditContent(e.target.value)} sx={{ fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", "Courier New", monospace' }} />
          <FormControlLabel sx={{ mt: 1 }} control={<Checkbox checked={editBackup} onChange={(e) => setEditBackup(e.target.checked)} />} label="Create timestamped backup before saving" />
        </DialogContent>
        <DialogActions>
          <Button
            onClick={() => {
              if (originalContent !== null && editContent !== originalContent) {
                const ok = window.confirm("Discard unsaved changes?")
                if (!ok) return
              }
              setEditOpen(false)
            }}
          >
            Cancel
          </Button>
          <Button
            variant="contained"
            disabled={saving}
            onClick={async () => {
              try {
                setSaving(true)
                await writeFile(token, editPath, editContent, typeof targetUserId === "number" ? targetUserId : undefined, editBackup)
                notify({ message: "Saved", severity: "success" })
                // keep dialog open on Save
                setOriginalContent(editContent)
                setLastSavedAt(new Date().toLocaleString())
                // refresh preview text in modal if still open
                if (previewOpen && previewType === "text") setPreviewText(editContent)
                // reload listing in case size/mtime changed
                load(path)
              } catch (e: any) {
                setError(e.response?.data?.message || "Save failed")
              } finally {
                setSaving(false)
              }
            }}
          >
            Save
          </Button>
          <Button
            variant="outlined"
            disabled={saving}
            onClick={async () => {
              try {
                setSaving(true)
                await writeFile(token, editPath, editContent, typeof targetUserId === "number" ? targetUserId : undefined, editBackup)
                notify({ message: "Saved", severity: "success" })
                setOriginalContent(editContent)
                setLastSavedAt(new Date().toLocaleString())
                if (previewOpen && previewType === "text") setPreviewText(editContent)
                load(path)
                setEditOpen(false)
              } catch (e: any) {
                setError(e.response?.data?.message || "Save failed")
              } finally {
                setSaving(false)
              }
            }}
          >
            Save & Close
          </Button>
        </DialogActions>
      </Dialog>
    </Box>
  )
}

export default FilesPage

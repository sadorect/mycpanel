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
  const [previewOpen, setPreviewOpen] = useState(false)
  const [previewPath, setPreviewPath] = useState("")
  const [editOpen, setEditOpen] = useState(false)
  const [editPath, setEditPath] = useState("")
  const [editContent, setEditContent] = useState("")
  const [isAdmin, setIsAdmin] = useState(false)
  const [targetUserId, setTargetUserId] = useState<number | "">("")
  const [users, setUsers] = useState<any[]>([])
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

  const renderActions = (it: any) => {
    const rel = path === "." ? it.name : `${path}/${it.name}`
    return (
      <>
        {it.isDir ? (
          <Button size="small" onClick={() => load(rel)}>
            Open
          </Button>
        ) : (
          <Button size="small" href={downloadFileUrl(rel, typeof targetUserId === "number" ? targetUserId : undefined)}>
            Download
          </Button>
        )}
        {!it.isDir && (
          <Button
            size="small"
            onClick={async () => {
              const lower = it.name.toLowerCase()
              const token = localStorage.getItem("token") || ""
              const base = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
              if (/(\.png|\.jpg|\.jpeg|\.gif|\.webp|\.svg)$/.test(lower)) {
                setPreviewText(null)
                setPreviewSrc(`${base}/files/raw?path=${encodeURIComponent(rel)}${token ? `&token=${encodeURIComponent(token)}` : ""}`)
                setPreviewType("image")
                setPreviewPath(rel)
                setPreviewOpen(true)
              } else if (/\.pdf$/.test(lower)) {
                setPreviewText(null)
                setPreviewSrc(`${base}/files/raw?path=${encodeURIComponent(rel)}${token ? `&token=${encodeURIComponent(token)}` : ""}`)
                setPreviewType("pdf")
                setPreviewPath(rel)
                setPreviewOpen(true)
              } else if (/(\.txt|\.md|\.log|\.json|\.js|\.ts|\.css|\.html|\.py|\.sh|\.yml|\.yaml|\.ini|\.conf|\.env)$/.test(lower)) {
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
                  setPreviewPath(rel)
                  setPreviewOpen(true)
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
        <Button size="small" href={zipUrl(rel, typeof targetUserId === "number" ? targetUserId : undefined)}>
          Zip
        </Button>
        <Button
          size="small"
          onClick={() => {
            setRenameFrom(rel)
            setRenameTo(rel)
            setRenameOpen(true)
          }}
        >
          Rename
        </Button>
        <Button
          size="small"
          color="error"
          onClick={async () => {
            try {
              await deletePath(token, rel, typeof targetUserId === "number" ? targetUserId : undefined)
              notify({ message: "Deleted", severity: "success" })
              load(path)
            } catch (e: any) {
              setError(e.response?.data?.message || "Failed to delete")
            }
          }}
        >
          Delete
        </Button>
      </>
    )
  }

  const renderRow = (it: any, style: React.CSSProperties = {}) => {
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
        <TableCell align="right">{renderActions(it)}</TableCell>
      </TableRow>
    )
  }

  const renderRows = () => {
    if (items.length > 200) {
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
          {items.length > 200 ? (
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
        }}
        maxWidth="lg"
        fullWidth
      >
        <DialogTitle>Preview{previewPath ? ` — ${previewPath}` : ""}</DialogTitle>
        <DialogContent dividers>
          {previewType === "image" && previewSrc && (
            <Box sx={{ border: "1px solid #ddd", p: 1 }}>
              {/* eslint-disable-next-line jsx-a11y/alt-text */}
              <img src={previewSrc} style={{ maxWidth: "100%", maxHeight: "80vh" }} />
            </Box>
          )}
          {previewType === "pdf" && previewSrc && (
            <Box sx={{ border: "1px solid #ddd", height: "80vh" }}>
              <iframe src={previewSrc} title="PDF Preview" style={{ width: "100%", height: "100%", border: 0 }} />
            </Box>
          )}
          {previewType === "text" && previewText && <Box sx={{ border: "1px solid #ddd", p: 1, whiteSpace: "pre-wrap", maxHeight: "70vh", overflow: "auto" }}>{previewText}</Box>}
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
            }}
          >
            Close
          </Button>
        </DialogActions>
      </Dialog>
    </Box>
  )
}

export default FilesPage

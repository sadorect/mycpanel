import React, { useEffect, useState } from "react"
import { Box, Typography, Breadcrumbs, Link as MLink, Button, Table, TableHead, TableRow, TableCell, TableBody, TextField, Alert, Dialog, DialogTitle, DialogContent, DialogActions } from "@mui/material"
import { listFiles, mkdir, deletePath, uploadFiles, downloadFileUrl, zipUrl, renamePath } from "../api/files"
import axios from "axios"

const FilesPage: React.FC = () => {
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
  const [uploadProgress, setUploadProgress] = useState<number | null>(null)
  const [previewSrc, setPreviewSrc] = useState<string | null>(null)
  const [previewText, setPreviewText] = useState<string | null>(null)

  const load = async (p: string) => {
    setLoading(true)
    setError("")
    try {
  const res = await listFiles(token, p)
  setItems(res.data.items)
      setPath(p)
    } catch (e: any) {
      setError(e.response?.data?.message || "Failed to load files")
    } finally {
      setLoading(false)
    }
  }

  useEffect(() => {
    load(".")
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const crumbs = path.split("/").filter(Boolean)
  const crumbPaths = crumbs.map((_, idx) => crumbs.slice(0, idx + 1).join("/"))

  const onUpload = async (ev: React.ChangeEvent<HTMLInputElement>) => {
    const files = ev.target.files
    if (!files) return
    try {
      // manual axios call to capture progress
      const form = new FormData()
      Array.from(files).forEach((f) => form.append("files", f))
      await axios.post("/api/files/upload", form, {
        baseURL: process.env.REACT_APP_API_BASE || "http://localhost:4000/api",
        params: { path },
        headers: { Authorization: `Bearer ${token}` },
        onUploadProgress: (e) => {
          if (e.total) setUploadProgress(Math.round((e.loaded / e.total) * 100))
        },
      })
      setUploadProgress(null)
      load(path)
    } catch (e: any) {
      setUploadProgress(null)
      setError(e.response?.data?.message || e.message || "Upload failed")
    }
  }

  const onMkdir = async () => {
    if (!newFolder) return
    const rel = path === "." ? newFolder : `${path}/${newFolder}`
    try {
      await mkdir(token, rel)
      setNewFolder("")
      load(path)
    } catch (e: any) {
      setError(e.response?.data?.message || "Failed to create directory")
    }
  }

  const enter = (name: string) => {
    const next = path === "." ? name : `${path}/${name}`
    load(next)
  }

  const up = () => {
    if (path === ".") return
    const parts = path.split("/").filter(Boolean)
    parts.pop()
    const parent = parts.length ? parts.join("/") : "."
    load(parent)
  }

  const onDelete = async (name: string) => {
    const target = path === "." ? name : `${path}/${name}`
    try {
      await deletePath(token, target)
      load(path)
    } catch (e: any) {
      setError(e.response?.data?.message || "Failed to delete")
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
      await renamePath(token, renameFrom, renameTo)
      setRenameOpen(false)
      load(path)
    } catch (e: any) {
      setError(e.response?.data?.message || "Failed to rename")
    }
  }

  return (
    <Box mt={8}>
      <Typography variant="h4" gutterBottom>
        Files
      </Typography>

      {error && <Alert severity="error" sx={{ mb: 2 }}>{error}</Alert>}
      {uploadProgress !== null && (
        <Alert severity="info" sx={{ mb: 2 }}>Uploading… {uploadProgress}%</Alert>
      )}

      <Breadcrumbs aria-label="breadcrumb" sx={{ mb: 2 }}>
        <MLink underline="hover" color="inherit" onClick={() => load(".")}>root</MLink>
        {crumbs.map((c, i) => (
          <MLink key={i} underline="hover" color="inherit" onClick={() => load(crumbPaths[i])}>{c}</MLink>
        ))}
      </Breadcrumbs>

      <Box display="flex" gap={2} mb={2}>
        <Button variant="outlined" onClick={up}>Up</Button>
        <Button variant="contained" component="label">
          Upload
          <input type="file" hidden multiple onChange={onUpload} />
        </Button>
        <TextField size="small" placeholder="New folder name" value={newFolder} onChange={(e) => setNewFolder(e.target.value)} />
        <Button variant="outlined" onClick={onMkdir}>Create Folder</Button>
      </Box>

      <Table size="small">
        <TableHead>
          <TableRow>
            <TableCell>Name</TableCell>
            <TableCell>Type</TableCell>
            <TableCell align="right">Size</TableCell>
            <TableCell>Modified</TableCell>
            <TableCell align="right">Actions</TableCell>
          </TableRow>
        </TableHead>
        <TableBody>
          {items.slice(page * rowsPerPage, page * rowsPerPage + rowsPerPage).map((it) => (
            <TableRow key={it.name} hover>
              <TableCell>{it.name}</TableCell>
              <TableCell>{it.isDir ? "Folder" : "File"}</TableCell>
              <TableCell align="right">{it.isDir ? "-" : it.size}</TableCell>
              <TableCell>{new Date(it.mtime).toLocaleString()}</TableCell>
              <TableCell align="right">
                {it.isDir ? (
                  <Button size="small" onClick={() => enter(it.name)}>Open</Button>
                ) : (
                  <Button size="small" href={downloadFileUrl(path === "." ? it.name : `${path}/${it.name}`)}>Download</Button>
                )}
                {!it.isDir && (
                  <Button size="small" onClick={async () => {
                    const rel = path === "." ? it.name : `${path}/${it.name}`
                    // basic type inference for preview
                    const lower = it.name.toLowerCase()
                    if (/(\.png|\.jpg|\.jpeg|\.gif|\.webp|\.svg)$/.test(lower)) {
                      const token = localStorage.getItem("token") || ""
                      const base = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
                      const url = `${base}/files/raw?path=${encodeURIComponent(rel)}${token ? `&token=${encodeURIComponent(token)}` : ""}`
                      setPreviewText(null)
                      setPreviewSrc(url)
                    } else if (/(\.txt|\.md|\.log|\.json|\.js|\.ts|\.css|\.html|\.py|\.sh|\.yml|\.yaml)$/.test(lower)) {
                      try {
                        setPreviewSrc(null)
                        const base = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
                        const res = await axios.get(`${base}/files/text`, { params: { path: rel }, headers: { Authorization: `Bearer ${token}` } })
                        setPreviewText(res.data.content)
                      } catch (err: any) {
                        setError(err.response?.data?.message || "Preview failed")
                      }
                    } else {
                      setError("Preview not supported for this file type")
                    }
                  }}>Preview</Button>
                )}
                <Button size="small" href={zipUrl(path === "." ? it.name : `${path}/${it.name}`)}>Zip</Button>
                <Button size="small" onClick={() => openRename(it.name)}>Rename</Button>
                <Button size="small" color="error" onClick={() => onDelete(it.name)}>Delete</Button>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>

      {(previewSrc || previewText) && (
        <Box mt={2}>
          <Typography variant="h6" gutterBottom>Preview</Typography>
          {previewSrc && (
            <Box sx={{ border: "1px solid #ddd", p: 1 }}>
              {/* eslint-disable-next-line @next/next/no-img-element */}
              <img src={previewSrc} alt="preview" style={{ maxWidth: "100%" }} />
            </Box>
          )}
          {previewText && (
            <Box sx={{ border: "1px solid #ddd", p: 1, whiteSpace: "pre-wrap", maxHeight: 400, overflow: "auto" }}>
              {previewText}
            </Box>
          )}
        </Box>
      )}

      <Dialog open={renameOpen} onClose={() => setRenameOpen(false)}>
        <DialogTitle>Rename</DialogTitle>
        <DialogContent>
          <TextField fullWidth label="New path" value={renameTo} onChange={(e) => setRenameTo(e.target.value)} />
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setRenameOpen(false)}>Cancel</Button>
          <Button variant="contained" onClick={doRename}>Rename</Button>
        </DialogActions>
      </Dialog>
    </Box>
  )
}

export default FilesPage

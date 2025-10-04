import http from "./http"

export const listFiles = (token: string, relPath = ".", userId?: number, opts?: { limit?: number; offset?: number; sortBy?: "name" | "size" | "mtime"; sortDir?: "asc" | "desc"; foldersFirst?: boolean }) => http.get(`/files`, { params: { path: relPath, userId, ...opts }, headers: { Authorization: `Bearer ${token}` } })

export const mkdir = (token: string, relPath: string, userId?: number) => http.post(`/files/mkdir`, { path: relPath, userId }, { headers: { Authorization: `Bearer ${token}` } })

export const renamePath = (token: string, from: string, to: string, userId?: number) => http.post(`/files/rename`, { from, to, userId }, { headers: { Authorization: `Bearer ${token}` } })

export const deletePath = (token: string, relPath: string, userId?: number) => http.delete(`/files`, { params: { path: relPath, userId }, headers: { Authorization: `Bearer ${token}` } })

export const bulkDelete = (token: string, paths: string[], userId?: number) => http.post(`/files/bulk-delete`, { paths, userId }, { headers: { Authorization: `Bearer ${token}` } })

export const uploadFiles = (token: string, relPath: string, files: File[], userId?: number, onUploadProgress?: (percent: number) => void, signal?: AbortSignal) => {
  const form = new FormData()
  files.forEach((f) => form.append("files", f))
  return http.post(`/files/upload`, form, {
    params: { path: relPath, userId },
    headers: { Authorization: `Bearer ${token}` },
    onUploadProgress: (e) => {
      if (typeof onUploadProgress === "function") {
        const total = e && typeof e.total === "number" ? e.total! : 0
        const loaded = e && typeof e.loaded === "number" ? e.loaded! : 0
        const pct = total > 0 ? Math.round((loaded * 100) / total) : 0
        onUploadProgress(pct)
      }
    },
    signal,
  })
}

export const downloadFileUrl = (relPath: string, userId?: number) => {
  const token = localStorage.getItem("token") || ""
  const API_BASE = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
  const base = `${API_BASE}/files/download?path=${encodeURIComponent(relPath)}${userId ? `&userId=${encodeURIComponent(String(userId))}` : ""}`
  return token ? `${base}&token=${encodeURIComponent(token)}` : base
}

export const zipUrl = (relPath: string, userId?: number) => {
  const token = localStorage.getItem("token") || ""
  const API_BASE = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"
  const base = `${API_BASE}/files/zip?path=${encodeURIComponent(relPath)}${userId ? `&userId=${encodeURIComponent(String(userId))}` : ""}`
  return token ? `${base}&token=${encodeURIComponent(token)}` : base
}

export const zipMulti = (token: string, paths: string[], userId?: number) => http.post(`/files/zip-multi`, { paths, userId }, { headers: { Authorization: `Bearer ${token}` }, responseType: "blob" })

export const writeFile = (token: string, relPath: string, content: string, userId?: number, backup: boolean = true) => http.post(`/files/write`, { path: relPath, content, backup, userId }, { headers: { Authorization: `Bearer ${token}` } })

export const zipSave = (token: string, destPath: string, options: { path?: string; paths?: string[]; userId?: number }) =>
  http.post(`/files/zip-save`, { destPath, ...options }, { headers: { Authorization: `Bearer ${token}` } })

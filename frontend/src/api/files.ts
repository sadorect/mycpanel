import axios from "axios"

const API_BASE = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"

export const listFiles = (token: string, relPath = ".", userId?: number) =>
  axios.get(`${API_BASE}/files`, { params: { path: relPath, userId }, headers: { Authorization: `Bearer ${token}` } })

export const mkdir = (token: string, relPath: string, userId?: number) =>
  axios.post(`${API_BASE}/files/mkdir`, { path: relPath, userId }, { headers: { Authorization: `Bearer ${token}` } })

export const renamePath = (token: string, from: string, to: string, userId?: number) =>
  axios.post(`${API_BASE}/files/rename`, { from, to, userId }, { headers: { Authorization: `Bearer ${token}` } })

export const deletePath = (token: string, relPath: string, userId?: number) =>
  axios.delete(`${API_BASE}/files`, { params: { path: relPath, userId }, headers: { Authorization: `Bearer ${token}` } })

export const uploadFiles = (token: string, relPath: string, files: File[], userId?: number) => {
  const form = new FormData()
  files.forEach((f) => form.append("files", f))
  return axios.post(`${API_BASE}/files/upload`, form, {
    params: { path: relPath, userId },
    headers: { Authorization: `Bearer ${token}` },
  })
}

export const downloadFileUrl = (relPath: string, userId?: number) => {
  const token = localStorage.getItem("token") || ""
  const base = `${API_BASE}/files/download?path=${encodeURIComponent(relPath)}${userId ? `&userId=${encodeURIComponent(String(userId))}` : ""}`
  return token ? `${base}&token=${encodeURIComponent(token)}` : base
}

export const zipUrl = (relPath: string, userId?: number) => {
  const token = localStorage.getItem("token") || ""
  const base = `${API_BASE}/files/zip?path=${encodeURIComponent(relPath)}${userId ? `&userId=${encodeURIComponent(String(userId))}` : ""}`
  return token ? `${base}&token=${encodeURIComponent(token)}` : base
}

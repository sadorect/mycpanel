import axios from "axios"

const API_BASE = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"

export const listFiles = (token: string, relPath = ".") =>
  axios.get(`${API_BASE}/files`, { params: { path: relPath }, headers: { Authorization: `Bearer ${token}` } })

export const mkdir = (token: string, relPath: string) =>
  axios.post(`${API_BASE}/files/mkdir`, { path: relPath }, { headers: { Authorization: `Bearer ${token}` } })

export const renamePath = (token: string, from: string, to: string) =>
  axios.post(`${API_BASE}/files/rename`, { from, to }, { headers: { Authorization: `Bearer ${token}` } })

export const deletePath = (token: string, relPath: string) =>
  axios.delete(`${API_BASE}/files`, { params: { path: relPath }, headers: { Authorization: `Bearer ${token}` } })

export const uploadFiles = (token: string, relPath: string, files: File[]) => {
  const form = new FormData()
  files.forEach((f) => form.append("files", f))
  return axios.post(`${API_BASE}/files/upload`, form, {
    params: { path: relPath },
    headers: { Authorization: `Bearer ${token}` },
  })
}

export const downloadFileUrl = (relPath: string) => {
  const token = localStorage.getItem("token") || ""
  const base = `${API_BASE}/files/download?path=${encodeURIComponent(relPath)}`
  return token ? `${base}&token=${encodeURIComponent(token)}` : base
}

export const zipUrl = (relPath: string) => {
  const token = localStorage.getItem("token") || ""
  const base = `${API_BASE}/files/zip?path=${encodeURIComponent(relPath)}`
  return token ? `${base}&token=${encodeURIComponent(token)}` : base
}

import axios from "axios"

const API_BASE = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"

export const login = async (email: string, password: string, captchaToken?: string, captchaAnswer?: string) => {
  return axios.post(`${API_BASE}/auth/login`, { email, password, captchaToken, captchaAnswer })
}

export const register = async (username: string, email: string, password: string, captchaToken?: string, captchaAnswer?: string) => {
  return axios.post(`${API_BASE}/auth/register`, { username, email, password, captchaToken, captchaAnswer })
}

export const forgotPassword = async (email: string, captchaToken?: string, captchaAnswer?: string) => {
  return axios.post(`${API_BASE}/auth/forgot-password`, { email, captchaToken, captchaAnswer })
}

export const resetPassword = async (token: string, newPassword: string, captchaToken?: string, captchaAnswer?: string) => {
  return axios.post(`${API_BASE}/auth/reset-password`, { token, newPassword, captchaToken, captchaAnswer })
}

export const getProfile = async (token: string) => {
  return axios.get(`${API_BASE}/auth/profile`, {
    headers: { Authorization: `Bearer ${token}` },
  })
}

export const getDashboard = async (token: string) => {
  return axios.get(`${API_BASE}/dashboard`, {
    headers: { Authorization: `Bearer ${token}` },
  })
}

export const resendActivation = async (email: string) => {
  return axios.post(`${API_BASE}/auth/resend-activation`, { email })
}

export const getCaptcha = async () => axios.get(`${API_BASE}/auth/captcha`)

export const checkAvailability = async (params: { email?: string; username?: string }) =>
  axios.get(`${API_BASE}/auth/check`, { params })

export const changePassword = async (token: string, currentPassword: string, newPassword: string) =>
  axios.post(`${API_BASE}/auth/change-password`, { currentPassword, newPassword }, {
    headers: { Authorization: `Bearer ${token}` }
  })

export const getAllUsers = async (token: string) =>
  axios.get(`${API_BASE}/admin/users`, { headers: { Authorization: `Bearer ${token}` } })

export const adminSetActive = (token: string, userId: number, active: boolean) =>
  axios.post(`${API_BASE}/admin/users/${userId}/activate`, { active }, { headers: { Authorization: `Bearer ${token}` } })

export const adminSetRole = (token: string, userId: number, roleId: number) =>
  axios.post(`${API_BASE}/admin/users/${userId}/role`, { roleId }, { headers: { Authorization: `Bearer ${token}` } })

export const adminResendActivation = (token: string, userId: number) =>
  axios.post(`${API_BASE}/admin/users/${userId}/resend-activation`, {}, { headers: { Authorization: `Bearer ${token}` } })

export const adminSendReset = (token: string, userId: number) =>
  axios.post(`${API_BASE}/admin/users/${userId}/send-reset`, {}, { headers: { Authorization: `Bearer ${token}` } })

export const adminListFileAudit = (token: string, params: { userId?: number; action?: string; from?: string; to?: string; limit?: number; offset?: number }) =>
  axios.get(`${API_BASE}/admin/file-audit`, { params, headers: { Authorization: `Bearer ${token}` } })

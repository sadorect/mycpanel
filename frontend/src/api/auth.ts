import axios from "axios"

const API_BASE = process.env.REACT_APP_API_BASE || "http://localhost:4000/api"

export const login = async (email: string, password: string) => {
  return axios.post(`${API_BASE}/auth/login`, { email, password })
}

export const register = async (username: string, email: string, password: string) => {
  return axios.post(`${API_BASE}/auth/register`, { username, email, password })
}

export const forgotPassword = async (email: string) => {
  return axios.post(`${API_BASE}/auth/forgot-password`, { email })
}

export const resetPassword = async (token: string, newPassword: string) => {
  return axios.post(`${API_BASE}/auth/reset-password`, { token, newPassword })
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

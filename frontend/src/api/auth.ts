import http from "./http"

export const fetchProgressDoc = async (token: string) => http.get(`/admin/docs/progress`, { headers: { Authorization: `Bearer ${token}` }, responseType: "text" as any })

export const login = async (email: string, password: string, captchaToken?: string, captchaAnswer?: string) => http.post(`/auth/login`, { email, password, captchaToken, captchaAnswer })

export const register = async (username: string, email: string, password: string, captchaToken?: string, captchaAnswer?: string) => http.post(`/auth/register`, { username, email, password, captchaToken, captchaAnswer })

export const forgotPassword = async (email: string, captchaToken?: string, captchaAnswer?: string) => http.post(`/auth/forgot-password`, { email, captchaToken, captchaAnswer })

export const resetPassword = async (token: string, newPassword: string, captchaToken?: string, captchaAnswer?: string) => http.post(`/auth/reset-password`, { token, newPassword, captchaToken, captchaAnswer })

export const getProfile = async (token: string) => http.get(`/auth/profile`, { headers: { Authorization: `Bearer ${token}` } })

export const getDashboard = async (token: string) => http.get(`/dashboard`, { headers: { Authorization: `Bearer ${token}` } })

export const resendActivation = async (email: string) => http.post(`/auth/resend-activation`, { email })

export const getCaptcha = async () => http.get(`/auth/captcha`)

export const checkAvailability = async (params: { email?: string; username?: string }) => http.get(`/auth/check`, { params })

export const changePassword = async (token: string, currentPassword: string, newPassword: string) => http.post(`/auth/change-password`, { currentPassword, newPassword }, { headers: { Authorization: `Bearer ${token}` } })

export const getAllUsers = async (token: string) => http.get(`/admin/users`, { headers: { Authorization: `Bearer ${token}` } })

export const adminSetActive = (token: string, userId: number, active: boolean) => http.post(`/admin/users/${userId}/activate`, { active }, { headers: { Authorization: `Bearer ${token}` } })

export const adminSetRole = (token: string, userId: number, roleId: number) => http.post(`/admin/users/${userId}/role`, { roleId }, { headers: { Authorization: `Bearer ${token}` } })

export const adminResendActivation = (token: string, userId: number) => http.post(`/admin/users/${userId}/resend-activation`, {}, { headers: { Authorization: `Bearer ${token}` } })

export const adminSendReset = (token: string, userId: number) => http.post(`/admin/users/${userId}/send-reset`, {}, { headers: { Authorization: `Bearer ${token}` } })

export const adminListFileAudit = (token: string, params: { userId?: number; action?: string; from?: string; to?: string; limit?: number; offset?: number }) => http.get(`/admin/file-audit`, { params, headers: { Authorization: `Bearer ${token}` } })

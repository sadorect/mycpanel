import React from "react"
import logo from "./logo.svg"
import "./App.css"
import { BrowserRouter as Router, Routes, Route, Navigate } from "react-router-dom"
import { CssBaseline } from "@mui/material"
import AppLayout from "./components/AppLayout"
import LoginPage from "./pages/LoginPage"
import RegisterPage from "./pages/RegisterPage"
import DashboardPage from "./pages/DashboardPage"
import ProfilePage from "./pages/ProfilePage"
import ForgotPasswordPage from "./pages/ForgotPasswordPage"
import ResetPasswordPage from "./pages/ResetPasswordPage"
import ActivationPage from "./pages/ActivationPage"
import FilesPage from "./pages/FilesPage"
import AdminUsersPage from "./pages/AdminUsersPage"
import { AuthProvider, RequireAuth } from "./components/AuthProvider"
import { NotificationsProvider } from "./components/Notifications"

function App() {
  return (
    <Router>
      <CssBaseline />
      <AuthProvider>
        <NotificationsProvider>
          <Routes>
            {/* Auth routes without layout */}
            <Route path="/login" element={<LoginPage />} />
            <Route path="/register" element={<RegisterPage />} />
            <Route path="/forgot-password" element={<ForgotPasswordPage />} />
            <Route path="/reset-password" element={<ResetPasswordPage />} />
            <Route path="/activate" element={<ActivationPage />} />
            {/* App routes with layout */}
            <Route
              path="/"
              element={
                <RequireAuth>
                  <AppLayout>
                    <DashboardPage />
                  </AppLayout>
                </RequireAuth>
              }
            />
            <Route
              path="/dashboard"
              element={
                <RequireAuth>
                  <AppLayout>
                    <DashboardPage />
                  </AppLayout>
                </RequireAuth>
              }
            />
            <Route
              path="/profile"
              element={
                <RequireAuth>
                  <AppLayout>
                    <ProfilePage />
                  </AppLayout>
                </RequireAuth>
              }
            />
            <Route
              path="/files"
              element={
                <RequireAuth>
                  <AppLayout>
                    <FilesPage />
                  </AppLayout>
                </RequireAuth>
              }
            />
            <Route
              path="/admin/users"
              element={
                <RequireAuth>
                  <AppLayout>
                    <AdminUsersPage />
                  </AppLayout>
                </RequireAuth>
              }
            />
            {/* Fallback */}
            <Route path="*" element={<Navigate to="/dashboard" />} />
          </Routes>
        </NotificationsProvider>
      </AuthProvider>
    </Router>
  )
}

export default App

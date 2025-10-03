import React, { createContext, useContext, useEffect, useMemo, useState } from "react"
import { useLocation, useNavigate } from "react-router-dom"
import { getProfile } from "../api/auth"

interface AuthContextType {
  token: string | null
  profile: any | null
  setToken: (t: string | null) => void
  setProfile: (p: any | null) => void
}

const AuthContext = createContext<AuthContextType | undefined>(undefined)

export const AuthProvider: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const [token, setTokenState] = useState<string | null>(() => localStorage.getItem("token"))
  const [profile, setProfileState] = useState<any | null>(() => {
    try {
      return JSON.parse(localStorage.getItem("profile") || "null")
    } catch {
      return null
    }
  })
  const [ready, setReady] = useState(false)

  const setToken = (t: string | null) => {
    setTokenState(t)
    if (t) localStorage.setItem("token", t)
    else localStorage.removeItem("token")
  }

  const setProfile = (p: any | null) => {
    setProfileState(p)
    try {
      if (p) localStorage.setItem("profile", JSON.stringify(p))
      else localStorage.removeItem("profile")
    } catch {}
  }

  useEffect(() => {
    const init = async () => {
      const t = localStorage.getItem("token")
      if (t) {
        try {
          const res = await getProfile(t)
          setProfile(res.data)
        } catch {
          setToken(null)
          setProfile(null)
        }
      }
      setReady(true)
    }
    init()
  }, [])

  const value = useMemo(() => ({ token, profile, setToken, setProfile }), [token, profile])
  if (!ready) return null
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>
}

export const useAuth = () => {
  const ctx = useContext(AuthContext)
  if (!ctx) throw new Error("useAuth must be used within AuthProvider")
  return ctx
}

export const RequireAuth: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const { token } = useAuth()
  const location = useLocation()
  const navigate = useNavigate()
  useEffect(() => {
    if (!token) navigate("/login", { replace: true, state: { from: location } })
  }, [token, navigate, location])
  if (!token) return null
  return <>{children}</>
}

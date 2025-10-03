import React, { createContext, useCallback, useContext, useMemo, useState } from "react"
import { Alert, AlertColor, Snackbar } from "@mui/material"

type Notification = {
  id: number
  message: string
  severity?: AlertColor
  duration?: number
}

type NotificationsContextType = {
  notify: (opts: { message: string; severity?: AlertColor; duration?: number }) => void
}

const NotificationsContext = createContext<NotificationsContextType | undefined>(undefined)

export const useNotifications = () => {
  const ctx = useContext(NotificationsContext)
  if (!ctx) throw new Error("useNotifications must be used within NotificationsProvider")
  return ctx
}

export const NotificationsProvider: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const [items, setItems] = useState<Notification[]>([])

  const notify = useCallback((opts: { message: string; severity?: AlertColor; duration?: number }) => {
    const id = Date.now() + Math.floor(Math.random() * 1000)
    setItems((prev) => [...prev, { id, message: opts.message, severity: opts.severity || "info", duration: opts.duration || 3500 }])
  }, [])

  const handleClose = useCallback((id: number) => setItems((prev) => prev.filter((x) => x.id !== id)), [])

  const value = useMemo(() => ({ notify }), [notify])

  return (
    <NotificationsContext.Provider value={value}>
      {children}
      {items.map((n) => (
        <Snackbar key={n.id} open autoHideDuration={n.duration} onClose={() => handleClose(n.id)} anchorOrigin={{ vertical: "bottom", horizontal: "right" }}>
          <Alert onClose={() => handleClose(n.id)} severity={n.severity} variant="filled" sx={{ width: "100%" }}>
            {n.message}
          </Alert>
        </Snackbar>
      ))}
    </NotificationsContext.Provider>
  )
}

import React, { useCallback, useState } from "react"
import { Box } from "@mui/material"

type Props = {
  onFiles: (files: File[]) => void
}

const DragAndDrop: React.FC<Props> = ({ onFiles }) => {
  const [dragOver, setDragOver] = useState(false)

  const onDrop = useCallback(
    (e: React.DragEvent) => {
      e.preventDefault()
      setDragOver(false)
      const files = Array.from(e.dataTransfer.files || [])
      if (files.length) onFiles(files)
    },
    [onFiles]
  )

  const onDragOver = (e: React.DragEvent) => {
    e.preventDefault()
    setDragOver(true)
  }
  const onDragLeave = () => setDragOver(false)

  return (
    <Box
      onDrop={onDrop}
      onDragOver={onDragOver}
      onDragLeave={onDragLeave}
      sx={{
        border: "2px dashed #aaa",
        borderColor: dragOver ? "primary.main" : "#aaa",
        p: 2,
        textAlign: "center",
        cursor: "pointer",
      }}
    >
      Drag & drop files here to upload
    </Box>
  )
}

export default DragAndDrop

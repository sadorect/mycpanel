# Use official Node.js LTS image
FROM node:20-alpine

# Set working directory
WORKDIR /app

# Copy package.json and package-lock.json
COPY package*.json ./

# Install dependencies
RUN npm install --production

# Copy source code
COPY . .

# Build React app
RUN npm run build

# Expose frontend port
EXPOSE 3000

# Start the frontend (adjust if using custom script)
CMD ["npm", "start"]

# Web Admin Control Panel Development Project

## Project Overview

You are tasked with developing a comprehensive web-based admin control panel similar to cPanel/Virtualmin. This will be built using a modular, iterative approach where each phase must be fully functional before proceeding to the next.

## Core Architecture Requirements

### Technology Stack

- **Backend**: Node.js with Express.js or Python with FastAPI/Django
- **Frontend**: React.js or Vue.js with modern UI framework (Material-UI, Ant Design, or Tailwind CSS)
- **Database**: PostgreSQL or MySQL for main data, Redis for sessions/caching
- **Authentication**: JWT-based with role-based access control (RBAC)
- **API**: RESTful API with comprehensive documentation
- **Deployment**: Docker containers with docker-compose for easy deployment

### Project Structure

Create a monorepo structure with:

```
/control-panel
├── /backend          # API server
├── /frontend         # React/Vue application
├── /shared           # Shared utilities and types
├── /docker           # Docker configurations
├── /docs             # Documentation
├── /scripts          # Build and deployment scripts
└── /tests            # Integration and e2e tests
```

## Phase 1: Foundation & Authentication (Week 1-2)

**Deliverable**: Fully functional user authentication system

### Requirements:

1. **User Management System**

   - User registration, login, logout
   - Password reset functionality
   - Role-based permissions (Admin, User, Guest)
   - Session management with JWT tokens
   - Account activation via email

2. **Basic Dashboard**

   - Clean, responsive UI with sidebar navigation
   - User profile management
   - Basic system information display
   - Logout functionality

3. **Security Features**
   - Input validation and sanitization
   - Rate limiting for API endpoints
   - CORS configuration
   - Basic audit logging

### Acceptance Criteria:

- [ ] Users can register, login, and logout successfully
- [ ] Password reset works via email
- [ ] Dashboard displays user information
- [ ] All forms have proper validation
- [ ] Session management works correctly
- [ ] Basic security measures are implemented

## Phase 2: File Management System (Week 3-4)

**Deliverable**: Complete file manager with upload/download capabilities

### Requirements:

1. **File Browser**

   - Directory navigation with breadcrumb
   - File and folder listing with details (size, date, permissions)
   - Multiple file selection
   - Search functionality within directories

2. **File Operations**

   - Upload files (single and batch)
   - Download files and folders (as zip)
   - Create, rename, delete files/folders
   - Copy and move operations
   - File permissions management (chmod)

3. **File Editor**
   - Syntax-highlighted code editor for common file types
   - Save functionality with backup creation
   - File preview for images, text files

### Acceptance Criteria:

- [ ] File browser navigation works smoothly
- [ ] All file operations function correctly
- [ ] File editor saves changes properly
- [ ] Upload progress indicators work
- [ ] Proper error handling for all operations

## Phase 3: System Monitoring & Process Management (Week 5-6)

**Deliverable**: Real-time system monitoring and process control

### Requirements:

1. **System Information**

   - CPU usage, memory usage, disk space
   - Network statistics
   - System uptime and load averages
   - Real-time updates via WebSocket

2. **Process Management**

   - Running processes list with details
   - Start, stop, restart processes
   - Process resource usage monitoring
   - Service status monitoring (Apache, MySQL, etc.)

3. **Log Viewer**
   - System logs display with filtering
   - Real-time log streaming
   - Log download functionality
   - Search and filter capabilities

### Acceptance Criteria:

- [ ] System metrics display accurately in real-time
- [ ] Process management operations work correctly
- [ ] Log viewer shows current and historical logs
- [ ] WebSocket connections handle disconnections gracefully

## Phase 4: Database Management (Week 7-8)

**Deliverable**: Complete database administration interface

### Requirements:

1. **Database Server Management**

   - Multiple database server connections (MySQL, PostgreSQL)
   - Database creation, deletion, backup
   - User and privilege management
   - Database size and statistics

2. **Database Browser**

   - Table browsing with pagination
   - SQL query interface with syntax highlighting
   - Data export (CSV, SQL, JSON)
   - Table structure viewer and editor

3. **Backup & Restore**
   - Automated backup scheduling
   - Manual backup creation
   - Backup restoration interface
   - Backup file management

### Acceptance Criteria:

- [ ] Can connect to and manage multiple databases
- [ ] SQL queries execute correctly with proper error handling
- [ ] Backup and restore operations work reliably
- [ ] Database operations are properly logged

## Critical Migration Requirements

### Virtualmin Backup Compatibility

This control panel MUST support seamless migration from Virtualmin installations. Key requirements:

1. **Backup File Support**

   - Parse Virtualmin .tar.gz backup archives
   - Handle both full system and individual domain backups
   - Support encrypted Virtualmin backups
   - Validate backup file integrity before processing

2. **Data Migration Priorities**

   - **Websites**: Complete file structure, permissions, and configurations
   - **Databases**: All MySQL/PostgreSQL databases with users and permissions
   - **Email**: All email accounts, mailboxes, aliases, and filters
   - **DNS**: Complete zone files and all record types
   - **SSL Certificates**: All SSL/TLS certificates and private keys
   - **Cron Jobs**: All scheduled tasks and scripts

3. **Migration Validation**
   - Pre-migration analysis and compatibility checks
   - Post-migration verification and testing
   - Rollback capability for failed migrations
   - Detailed migration logs and error reporting

## Development Guidelines

### Code Quality Standards

- Write clean, documented, and testable code
- Follow established coding conventions for chosen languages
- Implement comprehensive error handling
- Add unit tests for critical functions
- Use TypeScript for frontend if using React/Vue

### Security Requirements

- Validate all user inputs
- Implement proper authentication checks on all endpoints
- Use parameterized queries to prevent SQL injection
- Implement rate limiting and CSRF protection
- Log all administrative actions
- **SSL/TLS encryption for all communications**
- **Secure client portal access with role-based permissions**

### Performance Considerations

- Implement caching for frequently accessed data
- Use lazy loading for large datasets
- Optimize database queries
- Compress responses where appropriate
- Implement connection pooling for databases
- **Optimize for single-server performance**
- **Efficient resource usage for multiple client projects**

### Documentation Requirements

- API documentation with request/response examples
- Installation and setup instructions
- User manual for each feature
- Code comments for complex logic
- Database schema documentation
- **Client portal user guide**
- **Backup and recovery procedures**

## Success Criteria for Each Phase

1. **Functionality**: All features work as specified
2. **Testing**: Comprehensive testing with edge cases
3. **Documentation**: Complete API and user documentation
4. **Security**: Security review and penetration testing
5. **Performance**: Load testing and optimization
6. **Deployment**: Docker containerization with deployment scripts

## Getting Started Instructions

1. Set up the project structure as specified
2. Initialize git repository with proper .gitignore
3. Create development environment with Docker
4. Set up CI/CD pipeline for automated testing
5. Begin with Phase 1 implementation
6. Create detailed technical design document before coding
7. Implement comprehensive logging from the start

## Reporting and Communication

After each phase completion, provide:

- Demo of working functionality
- Technical documentation updates
- Known issues and limitations
- Performance metrics and testing results
- Next phase preparation requirements

Remember: Each phase must be fully functional and production-ready before moving to the next phase. Focus on building a solid foundation that can scale as we add more complex features.
You are free to act autonomously and run commands within the scope of this project. Only require my input when it is absolutely necessary for you to proceed.

Let me know if you need any clarifications

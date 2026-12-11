#!/usr/bin/env bash
# NoteDiscovery - Run script with port management
# Usage: ./run.sh [port]
# Default port: 8000 (from config.yaml)

set -euo pipefail

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# Default port from config.yaml
DEFAULT_PORT=8000
PORT="${1:-$DEFAULT_PORT}"

# Function to log messages
log_info() {
    echo -e "${BLUE}[INFO]${NC} $1"
}

log_success() {
    echo -e "${GREEN}[SUCCESS]${NC} $1"
}

log_warning() {
    echo -e "${YELLOW}[WARNING]${NC} $1"
}

log_error() {
    echo -e "${RED}[ERROR]${NC} $1"
}

# Check if running as root (not recommended but allowed)
if [[ $EUID -eq 0 ]]; then
    log_warning "Running as root. Consider running as a regular user."
fi

# Function to check and kill process on port
kill_port_process() {
    local port=$1
    local pids
    
    # Try different methods to find the process using the port
    # Method 1: lsof (most reliable on Linux/macOS)
    if command -v lsof >/dev/null 2>&1; then
        pids=$(lsof -ti:"$port" 2>/dev/null || true)
    fi
    
    # Method 2: ss (modern Linux)
    if [[ -z "$pids" ]] && command -v ss >/dev/null 2>&1; then
        pids=$(ss -ltnp "sport = :$port" 2>/dev/null | grep -oP 'pid=\K\d+' | sort -u || true)
    fi
    
    # Method 3: netstat (older systems)
    if [[ -z "$pids" ]] && command -v netstat >/dev/null 2>&1; then
        pids=$(netstat -ltnp 2>/dev/null | grep ":$port " | grep -oP 'pid=\K\d+' | sort -u || true)
    fi
    
    # Method 4: fuser (if available)
    if [[ -z "$pids" ]] && command -v fuser >/dev/null 2>&1; then
        pids=$(fuser "$port"/tcp 2>/dev/null || true)
    fi
    
    if [[ -n "$pids" ]]; then
        log_warning "Port $port is in use by process(es): $pids"
        for pid in $pids; do
            log_info "Killing process $pid..."
            # A process suspended with Ctrl+Z sits in state T and will not act on
            # SIGTERM until it is continued. Wake it first, otherwise the port
            # stays held and the forced kill below is the only way out.
            kill -CONT "$pid" 2>/dev/null || true
            kill -TERM "$pid" 2>/dev/null || true
        done
        
        # Wait for processes to terminate gracefully
        local count=0
        while [[ $count -lt 10 ]]; do
            local remaining=""
            for pid in $pids; do
                if kill -0 "$pid" 2>/dev/null; then
                    remaining="$remaining $pid"
                fi
            done
            if [[ -z "$remaining" ]]; then
                break
            fi
            sleep 1
            ((count++))
        done
        
        # Force kill if still running
        for pid in $pids; do
            if kill -0 "$pid" 2>/dev/null; then
                log_warning "Process $pid didn't terminate gracefully, force killing..."
                kill -KILL "$pid" 2>/dev/null || true
            fi
        done
        
        log_success "Port $port is now free"
    else
        log_info "Port $port is free"
    fi
}

# Function to build the application
build_app() {
    log_info "Building NoteDiscovery..."
    if go build -o noteclaw ./cmd/noteclaw; then
        log_success "Build completed successfully"
    else
        log_error "Build failed"
        exit 1
    fi
}

# Function to run the application
run_app() {
    local port=$1
    log_info "Starting NoteDiscovery on port $port..."
    log_info "Press Ctrl+C to stop"
    echo ""
    
    # Set the port via environment variable (overrides config.yaml)
    export PORT="$port"
    
    # Run the built binary
    exec ./noteclaw
}

# Main execution
main() {
    echo "========================================"
    echo "  NoteDiscovery - Development Runner"
    echo "========================================"
    echo ""
    
    # Check if Go is installed
    if ! command -v go >/dev/null 2>&1; then
        log_error "Go is not installed or not in PATH"
        exit 1
    fi
    
    log_info "Using port: $PORT"
    
    # Kill any existing process on the port
    kill_port_process "$PORT"
    
    # Build the application
    build_app
    
    # Run the application
    run_app "$PORT"
}

# Handle script termination
trap 'log_info "Script interrupted"; exit 130' INT TERM

# Run main
main "$@"
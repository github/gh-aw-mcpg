package logger

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
)

var logFileLogger = ForFile()

// FileLogger manages logging to a file with fallback to stderr
type FileLogger struct {
	lockable
	logFile     *os.File
	logger      *log.Logger
	logDir      string
	fileName    string
	useFallback bool
}

var (
	globalFileLogger *FileLogger
	globalLoggerMu   sync.RWMutex
	fileLoggerRef    = bindGlobalLogger(&globalLoggerMu, &globalFileLogger)
)

// fileLoggerFactory bundles the setup and error-handler for FileLogger.
var fileLoggerFactory = newLoggerFactory(
	func(file *os.File, logDir, fileName string) (*FileLogger, error) {
		fl := &FileLogger{
			logDir:   logDir,
			fileName: fileName,
			logFile:  file,
			logger:   log.New(file, "", 0),
		}
		log.Printf("Logging to file: %s", filepath.Join(logDir, fileName))
		logFileLogger.Printf("File logger created: logDir=%s, fileName=%s", logDir, fileName)
		return fl, nil
	},
	func(err error, logDir, fileName string) (*FileLogger, error) {
		logFileLogger.Printf("File logger init failed, falling back to stderr: logDir=%s, fileName=%s, error=%v", logDir, fileName, err)
		// Stderr is used (not stdout) to avoid corrupting the stdout JSON channel that
		// callers use to receive the gateway configuration output.
		return fallbackLoggerOnInitError(err, "Failed to initialize log file", "Falling back to stderr for logging", &FileLogger{
			logDir:      logDir,
			fileName:    fileName,
			useFallback: true,
			logger:      log.New(os.Stderr, "", 0),
		})
	},
)

// InitFileLogger initializes the global file logger
// If the log directory doesn't exist and can't be created, falls back to stderr
func InitFileLogger(logDir, fileName string) error {
	logFileLogger.Printf("Initializing file logger: logDir=%s, fileName=%s", logDir, fileName)
	return fileLoggerRef.initWithFallback(logDir, fileName, os.O_APPEND, fileLoggerFactory)
}

// Close closes the log file
func (fl *FileLogger) Close() error {
	return closeLogFileWithLock(&fl.lockable, fl.logFile, "file")
}

// LogLevel represents the severity of a log message
type LogLevel string

const (
	LogLevelInfo  LogLevel = "INFO"
	LogLevelWarn  LogLevel = "WARN"
	LogLevelError LogLevel = "ERROR"
	LogLevelDebug LogLevel = "DEBUG"
)

// AuditHash marks a precomputed delegation audit hash for preservation by
// LogWithAuditHashes and LogInfoWithAuditHashes. Only 32-character lowercase
// hexadecimal values are preserved; other values are sanitized normally.
type AuditHash string

// Log writes a log message with the specified level and category
func (fl *FileLogger) Log(level LogLevel, category, format string, args ...interface{}) {
	fl.logLine(level, category, format, nil, args...)
}

// LogWithAuditHashes preserves AuditHash arguments
// while sanitizing the rest of the log message.
func (fl *FileLogger) LogWithAuditHashes(level LogLevel, category, format string, args ...interface{}) {
	var auditHashes []string
	for _, arg := range args {
		if hash, ok := arg.(AuditHash); ok {
			auditHashes = append(auditHashes, string(hash))
		}
	}
	fl.logLine(level, category, format, auditHashes, args...)
}

func (fl *FileLogger) logLine(level LogLevel, category, format string, auditHashes []string, args ...interface{}) {
	fl.mu.Lock()
	defer fl.mu.Unlock()

	logLine := formatLogLineWithAuditHashes(level, category, format, auditHashes, args...)
	_ = writeAndSyncLogFile(fl.logFile, func() error {
		fl.logger.Println(logLine)
		return nil
	}, "")
}

// GetWriter returns the underlying io.Writer for the file logger
// It is retained as a test hook for checking file and stderr fallback sinks;
// production writes through the logging methods.
func (fl *FileLogger) GetWriter() io.Writer {
	fl.mu.Lock()
	defer fl.mu.Unlock()

	if fl.logFile != nil {
		return fl.logFile
	}
	return os.Stderr
}

// Global logging functions that use the global file logger

var fileLevelSink = newGlobalLevelSink(&globalLoggerMu, &globalFileLogger)

// logWithLevel is a helper that reduces code duplication for logging at
// different levels by delegating to the shared sink dispatcher.
func logWithLevel(level LogLevel, category, format string, args ...interface{}) {
	dispatchLevelToSinks(level, category, format, args, fileLevelSink)
}

func logWithAuditHashes(level LogLevel, category, format string, args ...interface{}) {
	withGlobalLogger(&globalLoggerMu, &globalFileLogger, func(fl *FileLogger) {
		fl.LogWithAuditHashes(level, category, format, args...)
	})
}

// The exported wrappers below follow the Log-Level Quad-Function Pattern
// documented in global_state.go, with shared per-level closure registration handled
// by newLevelLoggerFuncs.
var fileLevelLoggers = newLevelLoggerFuncs(logWithLevel)

// LogInfo logs an informational message to the unified file logger sink.
// The underlying filename depends on logger initialization. For
// destination-specific logging use LogInfoToMarkdown or LogInfoToServer.
func LogInfo(category, format string, args ...interface{}) {
	fileLevelLoggers.info(category, format, args...)
}

// LogInfoWithAuditHashes preserves AuditHash arguments while sanitizing the
// rest of the message.
func LogInfoWithAuditHashes(category, format string, args ...interface{}) {
	logWithAuditHashes(LogLevelInfo, category, format, args...)
}

// LogWarn logs a warning message to the unified file logger sink.
// The underlying filename depends on logger initialization. For
// destination-specific logging use LogWarnToMarkdown or LogWarnToServer.
func LogWarn(category, format string, args ...interface{}) {
	fileLevelLoggers.warn(category, format, args...)
}

// LogError logs an error message to the unified file logger sink.
// The underlying filename depends on logger initialization. For
// destination-specific logging use LogErrorToMarkdown or LogErrorToServer.
func LogError(category, format string, args ...interface{}) {
	fileLevelLoggers.error(category, format, args...)
}

// LogDebug logs a debug message to the unified file logger sink.
// The underlying filename depends on logger initialization. For
// destination-specific logging use LogDebugToMarkdown or LogDebugToServer.
func LogDebug(category, format string, args ...interface{}) {
	fileLevelLoggers.debug(category, format, args...)
}

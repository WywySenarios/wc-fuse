pipeline {
  agent none

  options {
    disableConcurrentBuilds()
    buildDiscarder(logRotator(numToKeepStr: '30'))
  }

  stages {
    stage('betterleaks') {
      agent { label 'betterleaks' }
      steps {
        withChecks('betterleaks') {
          sh 'betterleaks git . --redact --no-banner --verbose'
        }
      }
    }

    stage('verify') {
      parallel {
        stage('go') {
          agent { label 'go' }
          steps {
            withChecks('go') {
              sh './scripts/tests/gofmt'
              sh './scripts/tests/shell_parse'
              sh './scripts/tests/go_test'
            }
          }
        }

        stage('ansible') {
          agent { label 'uv' }
          steps {
            withChecks('ansible') {
              sh 'uv sync --frozen'
              sh './scripts/tests/ansible_syntax'
            }
          }
        }

        stage('real-mount') {
          agent { label 'dind' }
          steps {
            withChecks('real-mount') {
              sh '''
                docker run --rm --privileged \
                  -v /dev/fuse:/dev/fuse \
                  -v "$PWD":/src -w /src \
                  -e WC_FUSE_MOUNT_TEST=1 \
                  golang:1.27-alpine \
                  sh -c 'apk add --no-cache fuse3 bash git gcc musl-dev && CGO_ENABLED=1 go test -race ./fusefs/'
              '''
            }
          }
        }
      }
    }
  }
}

pipeline {
  agent { label 'go' }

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

    stage('test') {
      steps {
        withChecks('test') {
          sh './scripts/tests/gofmt'
          sh './scripts/tests/shell_parse'
          sh './scripts/tests/go_test'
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
              golang:1.24-alpine \
              sh -c 'apk add --no-cache fuse3 bash git && go test -race ./fusefs/'
          '''
        }
      }
    }
  }

  post {
    always {
      cleanWs()
    }
  }
}

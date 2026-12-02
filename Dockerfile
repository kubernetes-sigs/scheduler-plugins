# Copyright 2020 The Kubernetes Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

FROM golang:1.26 as builder

WORKDIR /go/src/sigs.k8s.io/scheduler-plugins
COPY . .

ARG RELEASE_VERSION
RUN RELEASE_VERSION=devel2026-v5.0.0-drpreemption make -f Makefile.kni build-noderesourcetopology-plugin

FROM registry.redhat.io/ubi9/ubi-minimal-pqc
COPY --from=builder /go/src/sigs.k8s.io/scheduler-plugins/bin/noderesourcetopology-plugin /bin/kube-scheduler
USER 65532:65532
WORKDIR /bin
CMD ["kube-scheduler"]

#!/usr/bin/env ruby
# Execute the workflow's real first-step ref guard against dispatch inputs.

require "open3"
require "yaml"

workflow = YAML.safe_load(File.read(ARGV.fetch(0)), permitted_classes: [], aliases: false)
guard = workflow.fetch("jobs").fetch("publish").fetch("steps").first
abort "workflow ref guard is not the first publish step" unless guard["name"] == "Require current workflow tooling"
expected_env = {
  "REF_TYPE" => "${{ github.ref_type }}",
  "REF_NAME" => "${{ github.ref_name }}",
  "DEFAULT_BRANCH" => "${{ github.event.repository.default_branch }}",
}
abort "workflow ref guard lost its GitHub ref inputs" unless guard["env"] == expected_env

[
  ["default", "branch", "main", 0],
  ["tag", "tag", "v0.251.0", 1],
  ["topic", "branch", "fix/old-tooling", 1],
].each do |name, ref_type, ref_name, expected|
  env = {
    "REF_TYPE" => ref_type,
    "REF_NAME" => ref_name,
    "DEFAULT_BRANCH" => "main",
    "PATH" => "/usr/bin:/bin",
  }
  stdout, stderr, status = Open3.capture3(env, "bash", "-euo", "pipefail", "-c", guard.fetch("run"))
  abort "#{name} workflow ref returned #{status.exitstatus}, want #{expected}: #{stderr}" unless status.exitstatus == expected
  abort "#{name} refusal does not name the selected ref: #{stdout}" if expected == 1 && !stdout.include?(ref_name)
end
